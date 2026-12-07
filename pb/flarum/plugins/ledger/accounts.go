package ledger

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// The account layer.
//
// Two kinds of account exist and they are not interchangeable:
//
//   - a SYSTEM account is the forum's own — the reward pool that issues
//     points, the liability account that absorbs spent ones. It is found by
//     its `code`, never by a member's id, and it is never balance-checked
//     because it is the SOURCE of value;
//   - a MEMBER account is one person's. It is found by `(user, kind)`, is
//     balance-checked on every debit, and may only ever transact with a
//     system account — the compliance boundary that makes a member-to-member
//     transfer impossible rather than merely unrouted.

// ensureSystemAccount returns the forum's account for a code, creating it
// on first use.
//
// It is idempotent and safe to call on every settlement: the fast path is
// one indexed read, and the create path runs inside the caller's
// transaction. The lazy creation matters for an instance that was already
// migrated when the plugin was enabled — a settlement must not fail because
// the seed step ran before the plugin existed in the process.
func ensureSystemAccount(app core.App, physical, code string) (*core.Record, error) {
	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", physical)
	}

	record, err := app.FindFirstRecordByFilter(collection, "code = {:code}",
		map[string]any{"code": code})
	if err == nil && record != nil {
		return record, nil
	}

	record = core.NewRecord(collection)
	record.Set("kind", code)
	record.Set("code", code)
	record.Set("balance", 0)
	record.Set("total_in", 0)
	record.Set("total_out", 0)

	if err := app.Save(record); err != nil {
		// A concurrent request may have created the same code between the
		// read and the write. The unique index is what decides, so a
		// failure here is resolved by reading again rather than by
		// guessing which request won.
		existing, findErr := app.FindFirstRecordByFilter(collection, "code = {:code}",
			map[string]any{"code": code})
		if findErr == nil && existing != nil {
			return existing, nil
		}
		return nil, errors.Wrapf(err, "ledger: the %q system account could not be created", code)
	}

	return record, nil
}

// ensureUserAccount returns a member's account of a kind, creating it on
// first use.
//
// A member's point account and their escrow account are SEPARATE rows:
// mixing them would make "what can I spend?" and "what is held for me?"
// one number, and a redemption could then spend value that is already
// promised to another freeze.
func ensureUserAccount(app core.App, physical, userID, kind string) (*core.Record, error) {
	if userID == "" {
		return nil, errors.New("ledger: a member account needs a user")
	}

	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", physical)
	}

	record, err := app.FindFirstRecordByFilter(collection,
		"user = {:user} && kind = {:kind}",
		map[string]any{"user": userID, "kind": kind})
	if err == nil && record != nil {
		return record, nil
	}

	record = core.NewRecord(collection)
	record.Set("user", userID)
	record.Set("kind", kind)
	record.Set("balance", 0)
	record.Set("total_in", 0)
	record.Set("total_out", 0)

	if err := app.Save(record); err != nil {
		// The `(user, kind)` unique index decides a race, exactly as the
		// system account's code does.
		existing, findErr := app.FindFirstRecordByFilter(collection,
			"user = {:user} && kind = {:kind}",
			map[string]any{"user": userID, "kind": kind})
		if findErr == nil && existing != nil {
			return existing, nil
		}
		return nil, errors.Wrapf(err, "ledger: the %q account of user %q could not be created", kind, userID)
	}

	return record, nil
}

// userAccountID returns a member's point account id, or "" when they have
// none.
//
// A read path uses this rather than `ensureUserAccount` because a READ must
// not create rows: a member who has never earned a point has no account, and
// a listing that created one for every account it rendered would write on
// every page load.
func (e *Engine) userAccountID(app core.App, userID string) (string, error) {
	if userID == "" {
		return "", nil
	}

	collection, err := app.FindCollectionByNameOrId(e.accounts)
	if err != nil {
		return "", errors.Wrapf(err, "ledger: the %q collection is missing", e.accounts)
	}

	record, err := app.FindFirstRecordByFilter(collection,
		"user = {:user} && kind = {:kind}",
		map[string]any{"user": userID, "kind": AccountUser})
	if err != nil || record == nil {
		return "", nil //nolint:nilerr // a member with no account has no balance, not an error
	}

	return record.Id, nil
}

// AccountSummary is what a member's profile and the API report.
//
// It carries the three numbers a member cares about — what they hold, what
// they have earned in total and what they have spent — plus what is frozen,
// and it is assembled from the ledger rather than from the cache wherever a
// number decides something.
type AccountSummary struct {
	// UserID is the member.
	UserID string
	// Balance is what the member can spend RIGHT NOW: the ledger balance
	// of their point account.
	Balance int64
	// Frozen is the value held in escrow for a redemption in progress.
	Frozen int64
	// Available is Balance − Frozen.
	//
	// It is the number a redemption checks. Because the freeze MOVES value
	// into the escrow account, a frozen amount is no longer in `Balance`,
	// so this is simply `Balance` — the field is kept because a caller
	// reading the API should not have to know that the freeze is a real
	// movement rather than a flag on the account.
	Available int64
	// TotalIn and TotalOut are the lifetime totals, which drive the level.
	TotalIn  int64
	TotalOut int64
	// AccountID is the point account's row id, empty when the member has
	// never held points.
	AccountID string
}

// Summary reads a member's account summary.
//
// The balance is read FROM THE LEDGER, not from the cache: a profile page
// is the surface where a wrong number is most visible, and the read is one
// indexed aggregate. The lifetime totals come from the same aggregate, so a
// single query answers the whole summary.
func (e *Engine) Summary(app core.App, userID string) (AccountSummary, error) {
	summary := AccountSummary{UserID: userID}

	if userID == "" {
		return summary, nil
	}

	accountID, err := e.userAccountID(app, userID)
	if err != nil {
		return summary, err
	}
	summary.AccountID = accountID

	if accountID == "" {
		// A member who has never earned a point has no account and no
		// history: zero is the truthful summary, not an error.
		return summary, nil
	}

	balance, err := e.balanceFromLedger(app, accountID)
	if err != nil {
		return summary, err
	}
	summary.Balance = balance
	summary.Available = balance

	in, out, err := e.lifetimeTotals(app, accountID)
	if err != nil {
		return summary, err
	}
	summary.TotalIn = in
	summary.TotalOut = out

	escrowID, err := e.escrowAccountID(app, userID)
	if err != nil {
		return summary, err
	}
	if escrowID != "" {
		frozen, err := e.balanceFromLedger(app, escrowID)
		if err != nil {
			return summary, err
		}
		summary.Frozen = frozen
	}

	return summary, nil
}

// lifetimeTotals returns what an account has received and paid out.
//
// `TotalIn` is what the member has EARNED, which is what the level is
// derived from — so spending never demotes anybody. A reversal reduces it
// again, because a reversed reward was never really earned.
//
// It is two queries for the same reason [Engine.balanceFromLedger] is: a
// `{:name}` placeholder inside a `Select` fragment is NOT substituted when
// the query also carries a `Where`, so a single `CASE`-over-both-legs
// aggregate silently returns zero. Each leg here is its own indexed read.
func (e *Engine) lifetimeTotals(app core.App, accountID string) (in, out int64, err error) {
	in, err = e.sumLeg(app, "to_account", accountID)
	if err != nil {
		return 0, 0, err
	}

	out, err = e.sumLeg(app, "from_account", accountID)
	if err != nil {
		return 0, 0, err
	}

	return in, out, nil
}

// escrowAccountID returns a member's escrow account id, or "" when they
// have none.
func (e *Engine) escrowAccountID(app core.App, userID string) (string, error) {
	collection, err := app.FindCollectionByNameOrId(e.accounts)
	if err != nil {
		return "", errors.Wrapf(err, "ledger: the %q collection is missing", e.accounts)
	}

	record, err := app.FindFirstRecordByFilter(collection,
		"user = {:user} && kind = {:kind}",
		map[string]any{"user": userID, "kind": AccountEscrow})
	if err != nil || record == nil {
		return "", nil //nolint:nilerr // a member with no freeze has no escrow account
	}

	return record.Id, nil
}

// PlatformTotal is the sum over every account.
//
// It is the daily reconciliation's measurement of the double-entry
// invariant: because every transaction moves an equal amount out of one
// account and into another, this sum is a CONSTANT — it is the total number
// of points the forum has ever issued, and it changes only when the forum
// issues or retires points, which no code path does. A change in this number
// between two runs is the strongest possible signal that something wrote a
// row it should not have.
type PlatformTotal struct {
	// Sum is the total across every account.
	Sum int64
	// Accounts is how many accounts were summed.
	Accounts int
	// Transactions is how many rows the ledger holds.
	Transactions int
}

// platformTotal sums every account's ledger balance.
//
// It is computed from the LEDGER, never from the cached column: the point
// of the measurement is to check the cache, and a measurement taken from the
// cache would check nothing.
func (e *Engine) platformTotal(app core.App) (PlatformTotal, error) {
	total := PlatformTotal{}

	var accounts []struct {
		ID string `db:"id"`
	}
	if err := app.DB().Select("id").From(e.accounts).All(&accounts); err != nil {
		return total, errors.Wrap(err, "ledger: the accounts could not be enumerated")
	}
	total.Accounts = len(accounts)

	for _, account := range accounts {
		balance, err := e.balanceFromLedger(app, account.ID)
		if err != nil {
			return total, err
		}
		total.Sum += balance
	}

	var count struct {
		Count int `db:"count"`
	}
	if err := app.DB().Select("COUNT(*) AS count").From(e.transactions).One(&count); err != nil {
		return total, errors.Wrap(err, "ledger: the transactions could not be counted")
	}
	total.Transactions = count.Count

	return total, nil
}
