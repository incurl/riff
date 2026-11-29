package hooks

import (
	"encoding/json"
	"log/slog"
	"math"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/incurl/riff/internal/webhook"
	"github.com/incurl/riff/pb/jobs"
)

// webhook_drain.go owns the delivery lifecycle: the row's states, the retry
// schedule, and the single attempt that the background queue performs.
//
// THE DRAIN GOROUTINE IS GONE. A delivery used to be picked up by a ticker
// that swept the table every 30 seconds; every delivery now carries its own
// durable queue task instead (pb/jobs), which re-enqueues itself for its next
// attempt. The row's `attempts` and `next_attempt_at` columns remain the
// record of the schedule — the operator reads them, and the queue reads them
// to decide the wait — so the two cannot disagree.

const (
	// webhookStatusPending is the initial state of a freshly enqueued
	// delivery, and the state a retry returns to.
	webhookStatusPending = "pending"

	// webhookStatusSuccess marks a delivery the receiver acknowledged with a
	// 2xx and a {"code": 0} body.
	webhookStatusSuccess = "success"

	// webhookStatusFailed marks a delivery the worker gave up on. The row
	// stays in the table for audit, but it is never attempted again.
	webhookStatusFailed = "failed"

	// webhookDeliveryMaxAttempts caps the retry count. 8 retries at the
	// backoff schedule below (1m, 2m, 4m, 8m, 16m, 30m, 30m, 30m) span about
	// two hours of wall-clock time, which is the upper bound on a receiver
	// being genuinely down before the operator should look at it.
	webhookDeliveryMaxAttempts = 8
)

// nowDateTime returns the current instant as a
// PocketBase DateTime. Pulled out as a package-level
// var so tests can pin the clock without monkey-
// patching time.Now. Used by both the outbox (for
// `next_attempt_at = now` on enqueue) and the drain
// (for backoff scheduling).
var nowDateTime = func() types.DateTime { return types.NowDateTime() }

// webhookDrainLog is the slog logger for the drain
// worker. Tests substitute a discard handler.
var webhookDrainLog = slog.Default()

// registerWebhookRecovery re-queues the deliveries that were already pending
// when the app started.
//
// THE PERIODIC DRAIN IS GONE. Every delivery now carries its own durable
// queue task (see pb/jobs), which the outbox enqueues and which re-enqueues
// itself for its next attempt — so nothing has to poll the table. What that
// design cannot cover is a row written by an OLDER binary (or by a process
// that died between the outbox insert and the task insert): its task does not
// exist, and no amount of waiting would create one.
//
// This boot-time sweep is that repair. It is not a poll: it runs once, on
// `OnServe`, and after it the queue owns the schedule.
func registerWebhookRecovery(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		defer func() { _ = e.Next() }()

		if jobs.FromApp(e.App) == nil {
			// No queue in this process (a bare test app). The rows stay
			// pending, which is the state a test asserts on.
			return nil
		}

		rows, err := e.App.FindRecordsByFilter("webhook_deliveries",
			"status={:s}", "next_attempt_at", 0, 0,
			map[string]any{"s": webhookStatusPending})
		if err != nil {
			webhookDrainLog.Warn("webhook recovery: query failed", "err", err)
			return nil
		}

		for _, row := range rows {
			if err := jobs.EnqueueWebhook(e.App, row.Id); err != nil {
				webhookDrainLog.Warn("webhook recovery: could not enqueue",
					"id", row.Id, "err", err)
			}
		}

		return nil
	})
}

// deliverWebhookDelivery attempts one delivery.
//
// It is the background queue's entry point. The returned duration is the
// delay before the next attempt, or zero when the delivery is finished — the
// queue re-enqueues the task for that delay, so the retry schedule stays in
// the ROW (where the operator reads `attempts` and `next_attempt_at`).
func deliverWebhookDelivery(app core.App, deliveryID string) (time.Duration, error) {
	row, err := app.FindRecordById("webhook_deliveries", deliveryID)
	if err != nil {
		// The row was deleted with its webhook; there is nothing to do, and
		// retrying would never change that.
		return 0, nil //nolint:nilerr // a deleted delivery is a finished task, not a failure
	}

	if row.GetString("status") != webhookStatusPending {
		// Already delivered or terminally failed — a duplicate task (the
		// recovery sweep racing the outbox, say) must not send twice.
		return 0, nil
	}

	return processOneDelivery(app, row), nil
}

// processOneDelivery attempts a single POST against
// the receiver the row points at. On 2xx-with-code-0
// the row is marked "success" with `delivered_at =
// now`. On any other outcome the row is updated with
// the new attempt count, the truncated error string,
// and a backoff-scheduled `next_attempt_at`. Past
// webhookDeliveryMaxAttempts the row is promoted to
// "failed" and never re-tried.
//
// All DB writes go through the OnRecord*Request
// chain (so the migrations' nil *Rule fields apply
// and the row's mutability is consistent with how
// the outbox wrote it).
func processOneDelivery(app core.App, row *core.Record) time.Duration {
	hook, err := app.FindRecordById("user_webhooks", row.GetString("user_webhook"))
	if err != nil {
		// The webhook was deleted between enqueue
		// and drain; the migration's CascadeDelete
		// should have removed the delivery row too,
		// but a race with a concurrent
		// DeleteUserWebhook is possible. Mark the
		// row failed so the operator can see why
		// it stalled.
		markWebhookDeliveryFailed(app, row, "webhook no longer exists", webhookDeliveryMaxAttempts+1)
		return 0
	}
	payload := row.GetString("payload")
	request := &webhook.Request{
		URL:           hook.GetString("url"),
		Label:         row.GetString("event_type"),
		SigningSecret: hook.GetString("signing_secret"),
		Payload:       json.RawMessage(payload),
	}
	if err := webhook.Post(request); err != nil {
		return scheduleWebhookRetry(app, row, err)
	}
	markWebhookDeliverySuccess(app, row)
	return 0
}

// markWebhookDeliverySuccess transitions the row to
// "success" and stamps `delivered_at`. `last_error`
// is cleared so a later eyeball of the table
// distinguishes fresh successes from re-runs.
func markWebhookDeliverySuccess(app core.App, row *core.Record) {
	row.Set("status", webhookStatusSuccess)
	row.Set("delivered_at", nowDateTime())
	row.Set("last_error", "")
	if err := app.Save(row); err != nil {
		webhookDrainLog.Warn("webhook drain: save success failed", "id", row.Id, "err", err)
	}
}

// scheduleWebhookRetry increments the attempt count,
// truncates the error, and pushes `next_attempt_at`
// forward by the backoff schedule. Past
// webhookDeliveryMaxAttempts the row is promoted to
// "failed" instead.
func scheduleWebhookRetry(app core.App, row *core.Record, deliveryErr error) time.Duration {
	attempts := int(row.GetInt("attempts")) + 1
	if attempts >= webhookDeliveryMaxAttempts {
		markWebhookDeliveryFailed(app, row, deliveryErr.Error(), attempts)
		return 0
	}
	delay := time.Duration(webhookBackoff(attempts)) * time.Second
	row.Set("attempts", attempts)
	row.Set("status", webhookStatusPending)
	row.Set("last_error", truncateWebhookError(deliveryErr.Error()))
	row.Set("next_attempt_at", nowDateTime().Add(delay))
	if err := app.Save(row); err != nil {
		webhookDrainLog.Warn("webhook drain: save retry failed", "id", row.Id, "err", err)
	}
	// The retry is scheduled by the queue, using this delay: the row's own
	// `next_attempt_at` is the record of when, not the mechanism.
	return delay
}

// markWebhookDeliveryFailed is the terminal
// transition. The row is left in place (audit) and
// flagged with the final error message.
func markWebhookDeliveryFailed(app core.App, row *core.Record, msg string, attempts int) {
	row.Set("status", webhookStatusFailed)
	row.Set("attempts", attempts)
	row.Set("last_error", truncateWebhookError(msg))
	row.Set("next_attempt_at", nowDateTime())
	if err := app.Save(row); err != nil {
		webhookDrainLog.Warn("webhook drain: save failed-status failed", "id", row.Id, "err", err)
	}
}

// webhookBackoff returns the delay (in seconds) before
// the Nth retry. The schedule is exponential with a
// 30-minute cap:
//
//	1 → 60s        (1m)
//	2 → 120s       (2m)
//	3 → 240s       (4m)
//	4 → 480s       (8m)
//	5 → 960s       (16m)
//	6 → 1800s      (30m)
//	7 → 1800s      (30m, cap)
//
// The cap matches webhookDeliveryMaxAttempts: every
// row gets 8 attempts spaced as above, totalling
// roughly 2 hours of wall-clock time before the
// "failed" transition.
func webhookBackoff(attempts int) int {
	if attempts < 1 {
		attempts = 1
	}
	const cap = 30 * 60 // 30 minutes in seconds
	base := 60 * int(math.Pow(2, float64(attempts-1)))
	if base > cap {
		return cap
	}
	return base
}

// truncateWebhookError bounds the stored error
// string. The last_error column is max 1000 chars;
// for very long chains we keep the head and drop
// the tail, preserving the most informative prefix
// (network errors, status codes, the first failed
// DNS resolution).
func truncateWebhookError(msg string) string {
	const max = 1000
	if len(msg) <= max {
		return msg
	}
	return msg[:max-1] + "…"
}
