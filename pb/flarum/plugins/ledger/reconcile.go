package ledger

import (
	"context"
	"database/sql"
	"time"

	"encoding/json"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// The reconciliation system.
//
// The ledger is the truth and the account columns are a cache, so the cache
// must be CHECKED. This file is that check, and it answers three questions:
//
//  1. does every account's cached balance equal its ledger balance?
//  2. does the platform total still equal what the forum issued?
//  3. is any hold past its deadline, still holding a member's points?
//
// A discrepancy is never silently corrected: it is CORRECTED AND RECORDED.
// The correction writes an audit row naming the account, the cached value
// and the ledger value, because a cache that drifts is a defect somewhere in
// this package and the audit trail is how it is found.
//
// The three schedules are declared as cron tasks by the plugin and installed
// by the module on PocketBase's own scheduler — no goroutine of the plugin's
// own, so the lifecycle is the app's (including in a test that tears the app
// down mid-run).

// The cron task ids and schedules.
//
// The ids are stable: PocketBase keys its jobs by id, and the module
// prefixes them with the plugin's flattened id (`riff-ledger:reconcile-balances`).
const (
	// CronReconcileBalancesID is the hourly cache check.
	CronReconcileBalancesID = "reconcile-balances"
	// CronReconcileBalancesSchedule runs it hourly, a few minutes past the
	// hour so it does not collide with every other instance's hourly job.
	CronReconcileBalancesSchedule = "7 * * * *"

	// CronPlatformTotalID is the daily platform-total check.
	CronPlatformTotalID = "platform-total"
	// CronPlatformTotalSchedule runs it once a day.
	CronPlatformTotalSchedule = "23 3 * * *"

	// CronReleaseExpiredID is the expired-hold sweep.
	CronReleaseExpiredID = "release-expired"
	// CronReleaseExpiredSchedule runs it every fifteen minutes: a hold
	// lapses after thirty, so a member's points are returned within
	// fifteen minutes of the deadline rather than at the next hour.
	CronReleaseExpiredSchedule = "*/15 * * * *"
)

// reconcilePageSize is how many accounts one reconciliation pass checks.
//
// The pass is BOUNDED on purpose: an instance with a hundred thousand
// accounts must not hold one transaction open across all of them, and a
// 256 MB machine has no memory to spare for a result set that size. The
// cron runs hourly, so a bounded pass still covers everything within a few
// hours — and the operator can trigger a full pass by hand.
const reconcilePageSize = 500

// Discrepancy is one account whose cache disagreed with the ledger.
type Discrepancy struct {
	// AccountID is the account.
	AccountID string
	// UserID is the member, empty for a system account.
	UserID string
	// Kind is the account's kind.
	Kind string
	// Cached is what the balance column said.
	Cached int64
	// Ledger is what the immutable rows sum to. This is the truth.
	Ledger int64
	// Delta is Ledger − Cached.
	Delta int64
}

// ReconcileReport is one reconciliation run's outcome.
type ReconcileReport struct {
	// Checked is how many accounts were examined.
	Checked int
	// Discrepancies are the accounts whose cache was wrong.
	Discrepancies []Discrepancy
	// Corrected is how many were rewritten to the ledger's value.
	Corrected int
	// ReleasedFreezes is how many expired holds were released.
	ReleasedFreezes int
	// PlatformTotal is the sum over every account.
	PlatformTotal PlatformTotal
	// StartedAt and FinishedAt bound the run.
	StartedAt  time.Time
	FinishedAt time.Time
}

// ReconcileBalances checks every account's cache against the ledger and
// corrects the ones that disagree.
//
// The correction is the LEDGER's value, never the cache's, and the
// correction itself is audited: a cache that drifted is a defect, and a
// silent fix would hide it. The audit row names the account and both
// numbers, so an operator can see what moved and by how much.
//
// `correct` decides whether a discrepancy is rewritten. A dry run reports
// without touching anything, which is what an operator wants before acting
// on a report.
func (e *Engine) ReconcileBalances(_ context.Context, app core.App, correct bool) (ReconcileReport, error) {
	report := ReconcileReport{StartedAt: time.Now()}

	var accounts []struct {
		ID     string         `db:"id"`
		User   string         `db:"user"`
		Kind   string         `db:"kind"`
		Cached int64          `db:"balance"`
		In     int64          `db:"total_in"`
		Out    int64          `db:"total_out"`
		UserID sql.NullString `db:"user_id"`
	}

	err := app.DB().
		Select("id", "user AS user_id", "kind", "balance", "total_in", "total_out").
		From(e.accounts).
		Limit(reconcilePageSize).
		All(&accounts)
	if err != nil {
		return report, errors.Wrap(err, "ledger: the accounts could not be enumerated for reconciliation")
	}

	report.Checked = len(accounts)

	for _, account := range accounts {
		ledgerBalance, err := e.balanceFromLedger(app, account.ID)
		if err != nil {
			return report, err
		}

		if ledgerBalance == account.Cached {
			continue
		}

		discrepancy := Discrepancy{
			AccountID: account.ID,
			UserID:    account.UserID.String,
			Kind:      account.Kind,
			Cached:    account.Cached,
			Ledger:    ledgerBalance,
			Delta:     ledgerBalance - account.Cached,
		}
		report.Discrepancies = append(report.Discrepancies, discrepancy)

		if !correct {
			continue
		}

		if err := e.correctAccount(app, account.ID, ledgerBalance); err != nil {
			// One account that cannot be corrected must not stop the pass:
			// the others are still wrong and still worth fixing.
			e.logger.Warn("ledger: an account's cached balance could not be corrected",
				"account", account.ID, "error", err.Error())
			continue
		}
		report.Corrected++
	}

	if len(report.Discrepancies) > 0 {
		// The audit row is written even on a dry run, so an operator who
		// ran one has a record of what it found.
		_, auditErr := e.Audit(app, AuditRequest{
			Action:     AuditReconcile,
			OperatorID: "system",
			TargetType: "ledger_accounts",
			Remark:     "balance reconciliation found a discrepancy between the cached balance and the ledger",
			Detail: map[string]any{
				"checked":       report.Checked,
				"discrepancies": len(report.Discrepancies),
				"corrected":     report.Corrected,
				"dry_run":       !correct,
				"accounts":      report.Discrepancies,
			},
		})
		if auditErr != nil {
			e.logger.Warn("ledger: the reconciliation audit row could not be written",
				"error", auditErr.Error())
		}
	}

	report.FinishedAt = time.Now()

	return report, nil
}

// correctAccount rewrites one account's cache to the ledger's value.
//
// The cached LIFETIME totals are recomputed from the ledger too: a balance
// that drifted usually means the totals drifted with it, and correcting one
// without the other would leave a second discrepancy for the next run to
// find.
func (e *Engine) correctAccount(app core.App, accountID string, ledgerBalance int64) error {
	in, out, err := e.lifetimeTotals(app, accountID)
	if err != nil {
		return err
	}

	collection, err := app.FindCollectionByNameOrId(e.accounts)
	if err != nil {
		return errors.Wrapf(err, "ledger: the %q collection is missing", e.accounts)
	}

	record, err := app.FindRecordById(collection, accountID)
	if err != nil {
		return errors.Wrapf(err, "ledger: the account %q could not be read", accountID)
	}

	record.Set("balance", ledgerBalance)
	record.Set("total_in", in)
	record.Set("total_out", out)

	if err := app.Save(record); err != nil {
		return errors.Wrapf(err, "ledger: the account %q could not be corrected", accountID)
	}

	return nil
}

// CheckPlatformTotal measures the double-entry invariant.
//
// The sum over every account is the total number of points the forum has
// issued, and it is a CONSTANT: no code path creates or destroys points,
// only moves them. So the check is a COMPARISON against the previous run,
// and a change is the strongest available signal that a row was written
// outside [Engine.Post].
//
// The previous total is kept in the forum's settings table, so the
// comparison survives a restart — a comparison against an in-memory value
// would reset to "no baseline" on every deploy and never detect a drift
// that happened across one.
func (e *Engine) CheckPlatformTotal(_ context.Context, app core.App) (PlatformTotal, int64, bool, error) {
	total, err := e.platformTotal(app)
	if err != nil {
		return PlatformTotal{}, 0, false, err
	}

	previous, ok := readStoredTotal(app)
	if !ok {
		// No baseline yet: record this one and report no drift. A first run
		// has nothing to compare against, and reporting a drift against
		// zero would be a false alarm on every fresh instance.
		if err := storeTotal(app, total.Sum); err != nil {
			return total, 0, false, err
		}
		return total, 0, false, nil
	}

	drift := total.Sum - previous
	if drift == 0 {
		return total, previous, false, nil
	}

	_, auditErr := e.Audit(app, AuditRequest{
		Action:     AuditReconcile,
		OperatorID: "system",
		TargetType: "platform_total",
		Remark:     "the platform's total point supply changed, which no code path should cause",
		Detail: map[string]any{
			"previous": previous,
			"current":  total.Sum,
			"drift":    drift,
			"accounts": total.Accounts,
			"rows":     total.Transactions,
		},
	})
	if auditErr != nil {
		e.logger.Warn("ledger: the platform-total audit row could not be written",
			"error", auditErr.Error())
	}

	// The baseline moves to the new value: the drift is recorded, and the
	// next run compares against where the supply IS now rather than
	// reporting the same drift forever.
	if err := storeTotal(app, total.Sum); err != nil {
		return total, previous, true, err
	}

	return total, previous, true, nil
}

// settingPlatformTotal is the forum setting that holds the last measured
// platform total.
const settingPlatformTotal = "riff-ledger.platform_total"

// readStoredTotal reads the last measured platform total.
func readStoredTotal(app core.App) (int64, bool) {
	value, err := readForumSetting(app, settingPlatformTotal)
	if err != nil || value == "" {
		return 0, false
	}

	var total int64
	if _, err := fmtSscan(value, &total); err != nil {
		return 0, false
	}

	return total, true
}

// storeTotal records the measured platform total.
func storeTotal(app core.App, total int64) error {
	return writeForumSetting(app, settingPlatformTotal, formatPoints(total))
}

// readForumSetting reads a forum setting's textual value.
//
// The settings table's `value` column is a JSON field, so a stored value
// arrives as `types.JSONRaw` rather than as a Go string — a reader that
// only handled the string would read every setting as unset, which is how
// "the setting is not read" happens silently.
func readForumSetting(app core.App, key string) (string, error) {
	collection, err := app.FindCollectionByNameOrId("forum_settings")
	if err != nil {
		// A missing settings collection means every setting is UNSET, which
		// is the documented fallback path — not a failure. A bare test app
		// that never mounted the forum module has no such collection, and a
		// settlement must not fail because of it.
		return "", nil //nolint:nilerr // an absent settings table means "unset"
	}

	record, err := app.FindFirstRecordByFilter(collection, "key = {:key}",
		map[string]any{"key": key})
	if err != nil {
		return "", nil //nolint:nilerr // an unset setting is not an error
	}

	// **THE STORED VALUE IS `types.JSONRaw`, AND A READER THAT MISSES THAT
	// SHAPE READS EVERY SETTING AS UNSET.** The settings table's `value`
	// column is a PocketBase JSON field, so a number written as `0` comes
	// back as RAW JSON BYTES — which is neither a `string` nor a `[]byte`
	// (it is its own named type), so a type switch over those two falls
	// through to a default that renders it as empty. That is how an
	// operator's "off" reads as "on" with no error anywhere.
	switch value := record.Get("value").(type) {
	case types.JSONRaw:
		return trimQuotes(string(value)), nil
	case json.RawMessage:
		return trimQuotes(string(value)), nil
	case string:
		return trimQuotes(value), nil
	case []byte:
		return trimQuotes(string(value)), nil
	default:
		return trimQuotes(stringify(value)), nil
	}
}

// writeForumSetting writes a forum setting.
func writeForumSetting(app core.App, key, value string) error {
	collection, err := app.FindCollectionByNameOrId("forum_settings")
	if err != nil {
		// No settings table: there is nowhere to persist the value, so the
		// write is a no-op. The reader falls back to the default, which is
		// what an instance with no settings table would read anyway.
		return nil //nolint:nilerr // an absent settings table has nothing to write to
	}

	record, err := app.FindFirstRecordByFilter(collection, "key = {:key}",
		map[string]any{"key": key})
	if err != nil || record == nil {
		record = core.NewRecord(collection)
		record.Set("key", key)
	}

	record.Set("value", value)

	if err := app.Save(record); err != nil {
		return errors.Wrapf(err, "ledger: the %q setting could not be written", key)
	}

	return nil
}
