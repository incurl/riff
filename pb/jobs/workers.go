package jobs

import (
	"context"
	"time"

	"github.com/mikestefanello/backlite"
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// Workers are the implementations of the four task kinds.
//
// Every field is an interface rather than a function so the queue package
// stays free of the vocabulary of the work it performs: `pb/jobs` knows the
// word "email", not the word "notification" or "memo". The implementations
// live in `pb/hooks`, which owns the data those tasks act on.
//
// A nil implementation is a valid configuration. Its queue accepts tasks and
// acks them without doing anything, which is what a test app that never
// installed an SMTP setting wants — and a partially wired instance must not
// crash on an empty interface.
type Workers struct {
	// Email delivers one inbox notification's email.
	Email EmailWorker
	// Webhook attempts one user-webhook delivery.
	Webhook WebhookWorker
	// MemoLinks fetches the link previews of one memo.
	MemoLinks MemoLinkWorker
	// MotionMedia inspects one attachment for an embedded video.
	MotionMedia MotionMediaWorker
	// MinifluxRefresh polls one feed.
	MinifluxRefresh MinifluxRefreshWorker
	// InkOSChapter writes one chapter through the writing pipeline.
	InkOSChapter InkOSChapterWorker
	// InkOSTranslation translates one book.
	InkOSTranslation InkOSTranslationWorker
	// InkOSReconstruction reconstructs one book's state.
	InkOSReconstruction InkOSReconstructionWorker
}

// EmailWorker delivers a notification email.
//
// It returns an error only for a TRANSIENT failure (the SMTP server refused
// the connection, timed out, or answered 4xx): that is what Backlite retries.
// "There is nothing to send" — no email setting, no address, the receiver
// deleted the notification — is a nil return.
type EmailWorker interface {
	DeliverNotificationEmail(ctx context.Context, notificationID, collection string) error
}

// WebhookWorker attempts one user-webhook delivery.
//
// It returns the duration after which the delivery must be retried, or zero
// when the delivery is finished. The RETRY SCHEDULE BELONGS TO THE ROW: the
// `webhook_deliveries` table stores `attempts` and `next_attempt_at`, and the
// operator reads both, so a second schedule inside the queue would make those
// columns lie. The worker therefore re-enqueues itself through the returned
// duration.
type WebhookWorker interface {
	DeliverWebhook(ctx context.Context, deliveryID string) (time.Duration, error)
}

// MemoLinkWorker fetches the link previews of one memo.
type MemoLinkWorker interface {
	FetchMemoLinks(ctx context.Context, memoID string) error
}

// MotionMediaWorker inspects one attachment for an embedded video.
type MotionMediaWorker interface {
	InspectMotionMedia(ctx context.Context, collection, recordID string) error
}

// MinifluxRefreshWorker polls one feed.
//
// It returns an error only for a failure the QUEUE should record. A feed that
// is simply broken — a 404, an unparseable document — is NOT one: the worker
// records that on the feed row (`parsing_error_msg`, `parsing_error_count`) and
// advances the schedule, because that is what the reader sees and what the
// scheduler acts on. An error here would be an internal fault: no database, a
// panic in the parser.
type MinifluxRefreshWorker interface {
	RefreshFeed(ctx context.Context, userID, feedID string, force bool) error
}

// InkOSChapterWorker writes one chapter.
//
// It returns an error only for a failure the QUEUE should record: a model that
// refused, a patch the reducer rejected, a book whose files could not be written.
// A chapter that is merely uninteresting to the auditor is NOT an error — the run
// completed, and its observations belong on the job row, not in the queue's
// failure list.
type InkOSChapterWorker interface {
	WriteChapter(ctx context.Context, task InkOSChapterTask) error
}

// runInkOSChapter is the chapter queue's processor.
func runInkOSChapter(ctx context.Context, worker InkOSChapterWorker, task InkOSChapterTask) error {
	if worker == nil || task.BookID == "" || task.Chapter < 1 {
		return nil
	}
	return worker.WriteChapter(ctx, task)
}

// runEmail is the email queue's processor.
func runEmail(ctx context.Context, worker EmailWorker, task EmailTask) error {
	if worker == nil || task.NotificationID == "" {
		return nil
	}
	return worker.DeliverNotificationEmail(ctx, task.NotificationID, task.NotificationCollection())
}

// runWebhook is the webhook queue's processor.
//
// A non-zero retry duration enqueues the SAME delivery again with a
// `wait_until` in the future; that is the only path by which a delivery is
// retried. An error is not swallowed (Backlite records it in the task's
// `error` column, which the dashboard shows), but with `MaxAttempts: 1` it
// does not produce a second attempt.
func runWebhook(ctx context.Context, app core.App, worker WebhookWorker, task WebhookTask) error {
	if worker == nil || task.DeliveryID == "" {
		return nil
	}

	retryAfter, err := worker.DeliverWebhook(ctx, task.DeliveryID)
	if err != nil {
		return errors.Wrap(err, "jobs: the webhook delivery failed")
	}
	if retryAfter <= 0 {
		return nil
	}

	service := FromApp(app)
	if service == nil {
		return nil
	}
	return service.reschedule(task, retryAfter)
}

// runMemoLinks is the link-preview queue's processor.
func runMemoLinks(ctx context.Context, worker MemoLinkWorker, task MemoLinksTask) error {
	if worker == nil || task.MemoID == "" {
		return nil
	}
	return worker.FetchMemoLinks(ctx, task.MemoID)
}

// runMotionMedia is the attachment-inspection queue's processor.
func runMotionMedia(ctx context.Context, worker MotionMediaWorker, task MotionMediaTask) error {
	if worker == nil || task.RecordID == "" {
		return nil
	}
	if task.Collection == "" {
		return errors.New("jobs: the motion-media task names no collection")
	}
	return worker.InspectMotionMedia(ctx, task.Collection, task.RecordID)
}

// EnqueueEmail queues one notification's email.
//
// `collection` is the table the row lives in: `notifications` for the memos
// inbox, `forum_notifications` for the forum.
//
// It is a no-op when the app runs no queue, which is the state of a bare test
// app: the caller (the inbox write hook) must never fail a notification
// because the background engine was not installed.
func EnqueueEmail(app core.App, collection, notificationID string) error {
	return enqueue(app, EmailTask{NotificationID: notificationID, Collection: collection})
}

// EnqueueWebhook queues one webhook delivery.
func EnqueueWebhook(app core.App, deliveryID string) error {
	return enqueue(app, WebhookTask{DeliveryID: deliveryID})
}

// EnqueueMemoLinks queues one memo's link-preview fetch.
func EnqueueMemoLinks(app core.App, memoID string) error {
	return enqueue(app, MemoLinksTask{MemoID: memoID})
}

// EnqueueMotionMedia queues one attachment's inspection.
func EnqueueMotionMedia(app core.App, collection, recordID string) error {
	return enqueue(app, MotionMediaTask{Collection: collection, RecordID: recordID})
}

// EnqueueMinifluxRefresh queues one feed's poll.
//
// A no-op when the app runs no queue, which is the state of a bare test app.
func EnqueueMinifluxRefresh(app core.App, userID, feedID string, force bool) error {
	return enqueue(app, MinifluxRefreshTask{FeedID: feedID, UserID: userID, Force: force})
}

// EnqueueInkOSChapter queues one chapter write.
//
// A no-op when the app runs no queue, which is the state of a bare test app.
func EnqueueInkOSChapter(app core.App, task InkOSChapterTask) error {
	return enqueue(app, task)
}

// InkOSTranslationWorker translates one book.
//
// It returns an error only for a failure the QUEUE should record: a model that
// refused, a segment the model answered wrongly, a project whose files could not
// be written. A translation that simply has nothing left to do is NOT an error —
// the run completed.
type InkOSTranslationWorker interface {
	TranslateBook(ctx context.Context, task InkOSTranslationTask) error
}

// runInkOSTranslation is the translation queue's processor.
func runInkOSTranslation(ctx context.Context, worker InkOSTranslationWorker, task InkOSTranslationTask) error {
	if worker == nil || task.BookID == "" {
		return nil
	}
	return worker.TranslateBook(ctx, task)
}

// EnqueueInkOSTranslation queues one book's translation.
//
// A no-op when the app runs no queue, which is the state of a bare test app.
func EnqueueInkOSTranslation(app core.App, task InkOSTranslationTask) error {
	return enqueue(app, task)
}

// InkOSReconstructionWorker reconstructs one book's state.
//
// It returns an error only for a failure the QUEUE should record: a model that
// refused, a delta the reducer rejected, a book whose files could not be
// written. A book with no chapters is NOT an error — the caller enqueued a
// reconstruction for a book that has nothing to reconstruct.
type InkOSReconstructionWorker interface {
	ReconstructBook(ctx context.Context, task InkOSReconstructionTask) error
}

// runInkOSReconstruction is the reconstruction queue's processor.
func runInkOSReconstruction(ctx context.Context, worker InkOSReconstructionWorker, task InkOSReconstructionTask) error {
	if worker == nil || task.BookID == "" {
		return nil
	}
	return worker.ReconstructBook(ctx, task)
}

// EnqueueInkOSReconstruction queues one book's reconstruction.
//
// A no-op when the app runs no queue, which is the state of a bare test app.
func EnqueueInkOSReconstruction(app core.App, task InkOSReconstructionTask) error {
	return enqueue(app, task)
}

// enqueue adds a task to the app's queue, if it has one.
func enqueue(app core.App, task backlite.Task) error {
	service := FromApp(app)
	if service == nil {
		return nil
	}
	_, err := service.Enqueue(task)
	return err
}

// runMinifluxRefresh is the feed-poll queue's processor.
//
// A missing feed is a clean no-op: the task is enqueued after the feed row
// commits, so a row deleted in between is a task that has nothing to do — not
// a failure worth retrying.
func runMinifluxRefresh(ctx context.Context, worker MinifluxRefreshWorker, task MinifluxRefreshTask) error {
	if worker == nil || task.FeedID == "" {
		return nil
	}
	return worker.RefreshFeed(ctx, task.UserID, task.FeedID, task.Force)
}
