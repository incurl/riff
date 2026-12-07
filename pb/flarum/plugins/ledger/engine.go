package ledger

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// The ledger core.
//
// Every movement of value in the forum goes through ONE function,
// [Engine.Post], and that function is the only place a transaction row is
// written. That is the design: a settlement path that could write a row
// without the double-entry invariant, the idempotency check and the balance
// update would be a second way to move money, and a second way to move
// money is a way to move it wrongly.
//
// # The double-entry invariant
//
// A transaction names a FROM account and a TO account of EQUAL amount, so
// the sum over every account of (credits − debits) is identically zero.
// Nothing in the forum can create or destroy points: it can only move them
// between accounts. The daily reconciliation measures that sum, and a
// non-zero result is a defect in this file and nowhere else.
//
// # Isolation
//
// PocketBase's `RunInTransaction` opens a SQLite transaction, and SQLite
// serialises writers: a second writer waits for the first to commit rather
// than interleaving. That gives the property the settlement path needs —
// "check the balance, then write" cannot be interleaved with another
// settlement — without any explicit isolation-level statement, which
// PocketBase's API does not expose. The idempotency index is what makes
// that safe even when two requests are in flight: one of them loses the
// unique constraint and reads the winner's row instead of writing a second
// settlement.

// Engine writes and reads the ledger.
//
// It is a value over the physical collection names and the app, so it costs
// nothing to build per request and holds no state of its own — a 256 MB
// instance has no memory to spare for a cache that the ledger itself
// already is.
type Engine struct {
	// app is the PocketBase app. A transaction-bound app is passed to the
	// methods that write, so a caller inside `RunInTransaction` sees its
	// own writes.
	app core.App
	// accounts, transactions, freezes, rules, levels, audit and
	// entitlements are the physical collection names, resolved once at
	// Register time because the host chooses the prefix.
	accounts     string
	transactions string
	freezes      string
	rules        string
	levels       string
	audit        string
	entitlements string
	// logger records the failures that must never be silent.
	logger Logger
}

// Logger is the narrow logging seam the engine needs.
//
// It is an interface so the engine can be tested without a `*slog.Logger`
// and so a failure in the logging itself cannot take a settlement down.
type Logger interface {
	// Error records a failure that needs an operator's attention.
	Error(msg string, args ...any)
	// Warn records a recoverable anomaly.
	Warn(msg string, args ...any)
	// Info records an ordinary outcome an operator may want to see.
	Info(msg string, args ...any)
}

// PostRequest is one movement of value.
type PostRequest struct {
	// IdempotencyKey makes the request safe to retry. It is REQUIRED and
	// UNIQUE: the same key can never produce two settlements.
	IdempotencyKey string
	// EventID names the business event that caused the movement. Two
	// settlements of one event are one settlement.
	EventID string
	// From is the account losing value; To is the account gaining it.
	From string
	To   string
	// Amount is in whole points and must be positive: the direction is
	// carried by the accounts, never by a sign.
	Amount int64
	// ActionType is why the value moved — one of the Action* constants.
	ActionType string
	// BusinessTargetID is the post, discussion or redemption the movement
	// is about. Optional.
	BusinessTargetID string
	// OperatorType and OperatorID record WHO caused it. A system
	// settlement has no operator id.
	OperatorType string
	OperatorID   string
	// Remark is the human-readable reason, carried permanently.
	Remark string
	// Reverses names the transaction this row offsets. It is set only on
	// a reversal entry.
	Reverses string
}

// PostResult is the outcome of a settlement.
type PostResult struct {
	// TransactionID is the row that was written, or the row that already
	// existed for this idempotency key.
	TransactionID string
	// Duplicate reports that the key had already been settled, so no new
	// row was written and no value moved twice.
	Duplicate bool
	// FromBalance and ToBalance are the accounts' balances AFTER the
	// settlement.
	FromBalance int64
	ToBalance   int64
}

// Sentinel errors the engine returns.
//
// They are exported so a caller can branch on them without matching on a
// message, and so the API layer can map each one onto the right status.
var (
	// ErrInsufficientFunds reports that the debited account cannot cover
	// the amount.
	ErrInsufficientFunds = errors.New("ledger: the account does not hold enough points")
	// ErrIdempotencyKeyRequired reports a settlement with no key, which
	// would be a settlement that cannot be retried safely.
	ErrIdempotencyKeyRequired = errors.New("ledger: an idempotency key is required")
	// ErrAmountNotPositive reports a zero or negative amount.
	ErrAmountNotPositive = errors.New("ledger: the amount must be a positive whole number of points")
	// ErrAmountTooLarge reports an amount above [MaxAmount].
	ErrAmountTooLarge = errors.New("ledger: the amount is larger than the ledger accepts")
	// ErrSameAccount reports a transfer whose two legs are one account.
	ErrSameAccount = errors.New("ledger: a transaction must move value between two different accounts")
	// ErrAccountNotFound reports a leg naming an account that does not
	// exist.
	ErrAccountNotFound = errors.New("ledger: the account does not exist")
	// ErrUserToUserTransfer reports an attempt to move points between two
	// members, which the compliance boundary forbids.
	ErrUserToUserTransfer = errors.New("ledger: points cannot be transferred between members")
	// ErrUnknownAction reports an action type the ledger does not know.
	ErrUnknownAction = errors.New("ledger: the action type is not one the ledger settles")
)

// Post settles one movement of value.
//
// It is the ONLY writer of `ledger_transactions`. Everything else in this
// plugin — the event settlements, the redemptions, the administrator's
// adjustments, the reversals — is a [PostRequest] handed to this function.
//
// The whole operation runs in ONE transaction: the balance check, the row
// write and both cached balances move together or not at all. A partially
// applied settlement would leave a row that says value moved and a balance
// that disagrees, which is exactly the inconsistency the reconciliation
// cron exists to find — so it must never be produced in the first place.
//
// A duplicate idempotency key returns the ORIGINAL transaction with
// `Duplicate` set, rather than an error: a retried request is a normal
// outcome of a network, not a failure, and answering an error would make a
// client that retried believe its settlement was lost.
//
// **`app` IS A PARAMETER, NOT `e.app`, AND THAT IS LOAD-BEARING.** The
// callers that compose several movements — a freeze, a redemption, a batch
// — open their own transaction and call this from inside it. Opening a
// SECOND transaction here on the outer app DEADLOCKS: SQLite has one
// writer, the inner `BEGIN` waits for the outer transaction to commit, and
// the outer transaction waits for the inner call to return. The freeze
// hung for the full two-minute test timeout before this was a parameter.
// A caller with no transaction of its own passes `e.app` and gets one.
func (e *Engine) Post(_ context.Context, app core.App, req PostRequest) (PostResult, error) {
	if err := validatePost(req); err != nil {
		return PostResult{}, err
	}

	var result PostResult

	err := app.RunInTransaction(func(txApp core.App) error {
		// The idempotency check comes FIRST, inside the transaction: a
		// retry must not even check a balance, because a balance check on
		// a duplicate would refuse a request whose settlement already
		// happened.
		if existing, err := e.findByIdempotencyKey(txApp, req.IdempotencyKey); err == nil && existing != nil {
			result, err = e.resultFor(txApp, existing)
			if err != nil {
				return err
			}
			result.Duplicate = true
			return nil
		}

		from, err := e.accountByID(txApp, req.From)
		if err != nil {
			return err
		}
		to, err := e.accountByID(txApp, req.To)
		if err != nil {
			return err
		}

		// THE COMPLIANCE BOUNDARY, enforced where value moves rather than
		// at the route: a member's account may only ever transact with a
		// SYSTEM account. There is no route that transfers between members
		// and no setting that enables one, and this is the check that
		// makes "there is no route" true even for a future contributor
		// who adds one by mistake.
		if isMemberAccount(from) && isMemberAccount(to) {
			return ErrUserToUserTransfer
		}

		// The balance is read FROM THE LEDGER, not from the cached column.
		// The cache is what a page renders; it is never what authorises a
		// spend, because a stale cache would authorise a spend the member
		// cannot cover.
		fromBalance, err := e.balanceFromLedger(txApp, from.Id)
		if err != nil {
			return err
		}

		if !isSystemAccount(from) && fromBalance < req.Amount {
			return errors.Wrapf(ErrInsufficientFunds,
				"the account holds %d and the settlement needs %d", fromBalance, req.Amount)
		}

		collection, err := txApp.FindCollectionByNameOrId(e.transactions)
		if err != nil {
			return errors.Wrapf(err, "ledger: the %q collection is missing", e.transactions)
		}

		record := core.NewRecord(collection)
		record.Set("event_id", req.EventID)
		record.Set("idempotency_key", req.IdempotencyKey)
		record.Set("from_account", from.Id)
		record.Set("to_account", to.Id)
		record.Set("amount", req.Amount)
		record.Set("precision", PointsPrecision)
		record.Set("action_type", req.ActionType)
		record.Set("business_target_id", req.BusinessTargetID)
		record.Set("status", StatusPosted)
		record.Set("remark", req.Remark)
		record.Set("operator_type", req.OperatorType)
		record.Set("operator_id", req.OperatorID)
		record.Set("reverses", req.Reverses)

		if err := txApp.Save(record); err != nil {
			// A unique-constraint failure on the idempotency key means a
			// concurrent request won the race. That is the SAME outcome as
			// finding the row at the top of this function, so it is
			// reported the same way — the loser reads the winner's row and
			// reports a duplicate rather than a failure.
			if existing, findErr := e.findByIdempotencyKey(txApp, req.IdempotencyKey); findErr == nil && existing != nil {
				result, err = e.resultFor(txApp, existing)
				if err != nil {
					return err
				}
				result.Duplicate = true
				return nil
			}
			return errors.Wrap(err, "ledger: the transaction could not be written")
		}

		// The cached balances move with the row. They are a cache, and a
		// cache that disagrees with the ledger is what reconciliation
		// corrects — but the common path must not be the one that makes
		// them disagree.
		if err := applyBalance(txApp, from, -req.Amount, 0, req.Amount); err != nil {
			return err
		}
		if err := applyBalance(txApp, to, req.Amount, req.Amount, 0); err != nil {
			return err
		}

		result = PostResult{
			TransactionID: record.Id,
			FromBalance:   fromBalance - req.Amount,
			ToBalance:     0,
		}

		toBalance, err := e.balanceFromLedger(txApp, to.Id)
		if err != nil {
			return err
		}
		result.ToBalance = toBalance

		return nil
	})
	if err != nil {
		return PostResult{}, err
	}

	return result, nil
}

// validatePost rejects a request that could not produce a sound row.
//
// The checks live here rather than at each call site because a settlement
// path that skips one of them is a way to write a row the ledger cannot
// reconcile.
func validatePost(req PostRequest) error {
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return ErrIdempotencyKeyRequired
	}
	if req.Amount <= 0 {
		return ErrAmountNotPositive
	}
	if req.Amount > MaxAmount {
		return ErrAmountTooLarge
	}
	if req.From == "" || req.To == "" {
		return ErrAccountNotFound
	}
	if req.From == req.To {
		return ErrSameAccount
	}
	if !isKnownAction(req.ActionType) {
		return errors.Wrapf(ErrUnknownAction, "%q", req.ActionType)
	}

	return nil
}

// knownActions is the set the ledger settles.
//
// A row with an action type outside it would be a row no rule, no report
// and no reconciliation understands, so the engine refuses to write one.
var knownActions = map[string]bool{
	ActionRegister:         true,
	ActionDailySignIn:      true,
	ActionCreateDiscussion: true,
	ActionCreatePost:       true,
	ActionPostLiked:        true,
	ActionPostFeatured:     true,
	ActionPostPinned:       true,
	ActionPostDeleted:      true,
	ActionViolation:        true,
	ActionReportValid:      true,
	ActionReportInvalid:    true,
	ActionAdminAdjust:      true,
	ActionRedeem:           true,
	ActionRedeemRefund:     true,
	ActionFreeze:           true,
	ActionUnfreeze:         true,
	ActionFreezeCommit:     true,
	ActionReverse:          true,
	ActionExpire:           true,
}

// isKnownAction reports whether the action type is one the ledger settles.
func isKnownAction(action string) bool { return knownActions[action] }

// isMemberAccount reports whether an account is a member's OWN account.
//
// Only the `user` kind qualifies. The ESCROW account is deliberately NOT
// one: it holds value on the forum's behalf while a redemption is in
// flight, and treating it as the member's own would make the freeze itself
// (points → escrow) a member-to-member transfer and refuse every
// redemption. The escrow is per-member so a commit cannot spend value
// frozen for somebody else, not so the member owns it.
func isMemberAccount(account *core.Record) bool {
	return account.GetString("kind") == AccountUser
}

// isSystemAccount reports whether an account is one of the forum's own.
//
// A system account is the SOURCE of value (the reward pool, the
// compensation account) and is never balance-checked: it issues points, so
// "does it hold enough?" is not a question the forum asks of itself. The
// escrow is one too — it is a holding account, and the forum's own
// settlement moves value into and out of it.
func isSystemAccount(account *core.Record) bool {
	return !isMemberAccount(account)
}

// findByIdempotencyKey returns the transaction a key already settled.
//
// A missing row is not an error — it is the ordinary case of a first
// settlement — so the caller distinguishes by the nil record.
func (e *Engine) findByIdempotencyKey(app core.App, key string) (*core.Record, error) {
	collection, err := app.FindCollectionByNameOrId(e.transactions)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.transactions)
	}

	record, err := app.FindFirstRecordByFilter(collection, "idempotency_key = {:key}",
		map[string]any{"key": key})
	if err != nil {
		return nil, nil //nolint:nilerr // a missing row is the ordinary first-settlement case
	}

	return record, nil
}

// resultFor rebuilds a [PostResult] from an existing row.
func (e *Engine) resultFor(app core.App, record *core.Record) (PostResult, error) {
	fromBalance, err := e.balanceFromLedger(app, record.GetString("from_account"))
	if err != nil {
		return PostResult{}, err
	}
	toBalance, err := e.balanceFromLedger(app, record.GetString("to_account"))
	if err != nil {
		return PostResult{}, err
	}

	return PostResult{
		TransactionID: record.Id,
		FromBalance:   fromBalance,
		ToBalance:     toBalance,
	}, nil
}

// accountByID reads one account row.
func (e *Engine) accountByID(app core.App, id string) (*core.Record, error) {
	collection, err := app.FindCollectionByNameOrId(e.accounts)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.accounts)
	}

	record, err := app.FindRecordById(collection, id)
	if err != nil {
		return nil, errors.Wrapf(ErrAccountNotFound, "account %q", id)
	}

	return record, nil
}

// balanceFromLedger returns an account's balance computed from the
// immutable rows.
//
// **THIS IS THE AUTHORITY.** The `ledger_accounts.balance` column is a
// cache for rendering, and every question that decides something — may
// this member afford this? — is answered from here.
//
// The balance is `SUM(credits) − SUM(debits)`, and it is TWO queries rather
// than one `CASE`-over-both-legs aggregate. That is not a style preference:
//
//   - dbx substitutes a `{:name}` placeholder in a `Select` fragment only
//     when the query carries no `Where` clause. A `CASE WHEN to_account =
//     {:account}` combined with a `Where` reaches SQLite with the
//     placeholder UNBOUND, every branch is false, and the aggregate
//     silently returns ZERO — which reads as "this account holds nothing"
//     rather than as an error. Measured on this codebase: the same
//     statement answers 100 with no `Where` and 0 with one.
//   - the two queries each use their own index (`from_account, created_at`
//     and `to_account, created_at`), where a single scan over both legs
//     would use neither.
//
// A dbx scan trap is avoided deliberately: `SUM` over no rows is NULL, and
// scanning NULL into a plain `string` is an ERROR rather than a zero value.
// The `COALESCE(…, 0)` in SQL makes the zero explicit, so an account with no
// history reads as zero without a Go-side NULL check.
func (e *Engine) balanceFromLedger(app core.App, accountID string) (int64, error) {
	credit, err := e.sumLeg(app, "to_account", accountID)
	if err != nil {
		return 0, err
	}

	debit, err := e.sumLeg(app, "from_account", accountID)
	if err != nil {
		return 0, err
	}

	return credit - debit, nil
}

// sumLeg sums one leg of the ledger for an account.
//
// `column` is one of the two leg columns and is never taken from a request:
// it is a literal in this package, so the string concatenation below cannot
// carry caller input into SQL.
func (e *Engine) sumLeg(app core.App, column, accountID string) (int64, error) {
	var rows []struct {
		Total int64 `db:"total"`
	}

	err := app.DB().
		Select("COALESCE(SUM(amount), 0) AS total").
		From(e.transactions).
		Where(dbx.HashExp{column: accountID}).
		All(&rows)
	if err != nil {
		return 0, errors.Wrapf(err, "ledger: the %s side of the account balance could not be summed", column)
	}

	if len(rows) == 0 {
		return 0, nil
	}

	return rows[0].Total, nil
}

// applyBalance moves an account's CACHED balance and lifetime totals.
//
// It is called inside the settlement's own transaction, so the cache and
// the row it came from commit together. The reconciliation cron recomputes
// both columns from the ledger and corrects them when they disagree — a
// correction that should never be needed, and whose occurrence is recorded
// in the audit trail precisely because it should never happen.
func applyBalance(app core.App, account *core.Record, delta, in, out int64) error {
	account.Set("balance", int64(account.GetInt("balance"))+delta)
	if in > 0 {
		account.Set("total_in", int64(account.GetInt("total_in"))+in)
	}
	if out > 0 {
		account.Set("total_out", int64(account.GetInt("total_out"))+out)
	}

	if err := app.Save(account); err != nil {
		return errors.Wrapf(err, "ledger: the cached balance of account %q could not be written", account.Id)
	}

	return nil
}

// Reverse writes the offsetting entry for a transaction.
//
// It is the ONLY way a mistake is corrected. The original row is never
// touched: a reversal is a NEW row moving the same amount in the opposite
// direction, carrying `reverses` so an auditor can see what it offsets.
//
// The reversal's idempotency key is derived from the original's, so
// reversing the same transaction twice cannot double-refund — the second
// call finds the key already settled and reports a duplicate.
func (e *Engine) Reverse(ctx context.Context, app core.App, transactionID, operatorID, operatorType, remark string) (PostResult, error) {
	collection, err := app.FindCollectionByNameOrId(e.transactions)
	if err != nil {
		return PostResult{}, errors.Wrapf(err, "ledger: the %q collection is missing", e.transactions)
	}

	original, err := app.FindRecordById(collection, transactionID)
	if err != nil {
		return PostResult{}, errors.Wrapf(ErrAccountNotFound, "transaction %q", transactionID)
	}

	if strings.TrimSpace(remark) == "" {
		return PostResult{}, errors.New("ledger: a reversal must record why it was made")
	}

	return e.Post(ctx, app, PostRequest{
		IdempotencyKey: "reverse:" + original.GetString("idempotency_key"),
		EventID:        original.GetString("event_id"),
		// The legs are SWAPPED: the value goes back where it came from.
		From:             original.GetString("to_account"),
		To:               original.GetString("from_account"),
		Amount:           int64(original.GetInt("amount")),
		ActionType:       ActionReverse,
		BusinessTargetID: original.GetString("business_target_id"),
		OperatorType:     operatorType,
		OperatorID:       operatorID,
		Remark:           remark,
		Reverses:         original.Id,
	})
}

// accountBalanceCached returns an account's CACHED balance.
//
// It exists for the surfaces that render a number and are reconciled
// elsewhere — the reconciliation report's "after" value, and an
// administrator's cache inspection. Every question that DECIDES something
// uses [Engine.balanceFromLedger] instead, because a stale cache must never
// authorise a spend.
func (e *Engine) accountBalanceCached(app core.App, accountID string) (int64, error) {
	account, err := e.accountByID(app, accountID)
	if err != nil {
		return 0, err
	}

	return int64(account.GetInt("balance")), nil
}

// Entry is one row of the ledger, as a read path returns it.
type Entry struct {
	// ID is the transaction's record id.
	ID string
	// EventID and IdempotencyKey are the row's provenance.
	EventID        string
	IdempotencyKey string
	// FromAccount and ToAccount are the two legs' account ids.
	FromAccount string
	ToAccount   string
	// Amount is in whole points, always positive.
	Amount int64
	// ActionType is why the value moved.
	ActionType string
	// BusinessTargetID is the object the movement is about.
	BusinessTargetID string
	// Status is the row's status.
	Status string
	// Remark is the recorded reason.
	Remark string
	// OperatorType and OperatorID record who caused it.
	OperatorType string
	OperatorID   string
	// Reverses names the row this one offsets, for a reversal.
	Reverses string
	// CreatedAt is when the row was written.
	CreatedAt time.Time
	// Direction is "debit" or "credit" RELATIVE TO THE ACCOUNT THE QUERY
	// WAS SCOPED TO. A row between two system accounts has no direction
	// for a member, and the read path leaves it empty rather than guessing.
	Direction string
}

// ListEntries returns one page of an account's history, newest first.
//
// The paging is over an INDEXED column pair (`from_account, created_at`
// and `to_account, created_at`), so a member with a long history reads one
// page rather than scanning it. The total is a separate COUNT, which is
// what a page count needs.
//
// The filter is a dbx EXPRESSION, not PocketBase's filter grammar: the
// grammar has no `in` and no `or` over two columns in the shape this needs,
// and `CountRecords` hands a dbx expression to the driver verbatim (its
// text is SQL `AND`, not `&&`).
func (e *Engine) ListEntries(app core.App, accountID, actionType string, limit, offset int) ([]Entry, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	conditions := []dbx.Expression{
		dbx.Or(
			dbx.HashExp{"from_account": accountID},
			dbx.HashExp{"to_account": accountID},
		),
	}
	if actionType != "" {
		conditions = append(conditions, dbx.HashExp{"action_type": actionType})
	}
	where := dbx.And(conditions...)

	type row struct {
		ID               string         `db:"id"`
		EventID          string         `db:"event_id"`
		IdempotencyKey   string         `db:"idempotency_key"`
		FromAccount      string         `db:"from_account"`
		ToAccount        string         `db:"to_account"`
		Amount           int64          `db:"amount"`
		ActionType       string         `db:"action_type"`
		BusinessTargetID sql.NullString `db:"business_target_id"`
		Status           string         `db:"status"`
		Remark           sql.NullString `db:"remark"`
		OperatorType     string         `db:"operator_type"`
		OperatorID       sql.NullString `db:"operator_id"`
		Reverses         sql.NullString `db:"reverses"`
		CreatedAt        string         `db:"created_at"`
	}

	var rows []row

	err := app.DB().
		Select("id", "event_id", "idempotency_key", "from_account", "to_account",
			"amount", "action_type", "business_target_id", "status", "remark",
			"operator_type", "operator_id", "reverses", "created_at").
		From(e.transactions).
		Where(where).
		OrderBy("created_at DESC", "id DESC").
		Limit(int64(limit)).
		Offset(int64(offset)).
		All(&rows)
	if err != nil {
		return nil, 0, errors.Wrap(err, "ledger: the history could not be read")
	}

	entries := make([]Entry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, Entry{
			ID:               r.ID,
			EventID:          r.EventID,
			IdempotencyKey:   r.IdempotencyKey,
			FromAccount:      r.FromAccount,
			ToAccount:        r.ToAccount,
			Amount:           r.Amount,
			ActionType:       r.ActionType,
			BusinessTargetID: r.BusinessTargetID.String,
			Status:           r.Status,
			Remark:           r.Remark.String,
			OperatorType:     r.OperatorType,
			OperatorID:       r.OperatorID.String,
			Reverses:         r.Reverses.String,
			CreatedAt:        parseLedgerTime(r.CreatedAt),
			Direction:        directionFor(accountID, r.FromAccount, r.ToAccount),
		})
	}

	total, err := e.countEntries(app, where)
	if err != nil {
		return nil, 0, err
	}

	return entries, total, nil
}

// countEntries counts the rows a listing's filter matches.
func (e *Engine) countEntries(app core.App, where dbx.Expression) (int, error) {
	var total struct {
		Count int `db:"count"`
	}

	err := app.DB().
		Select("COUNT(*) AS count").
		From(e.transactions).
		Where(where).
		One(&total)
	if err != nil {
		// `One` returns sql.ErrNoRows only when nothing matched, which a
		// COUNT never does — so an error here is a real failure.
		return 0, errors.Wrap(err, "ledger: the history could not be counted")
	}

	return total.Count, nil
}

// directionFor resolves a row's direction relative to the scoped account.
func directionFor(accountID, from, to string) string {
	switch accountID {
	case from:
		return EntryDebit
	case to:
		return EntryCredit
	default:
		return ""
	}
}

// parseLedgerTime reads a stored timestamp.
//
// The column is an autodate, which SQLite stores as text in PocketBase's
// `types.DefaultDateLayout`. A value that cannot be parsed reads as the
// zero time rather than failing the whole listing: a malformed timestamp on
// one row is a cosmetic problem, and refusing a member's entire history
// over it would be worse.
func parseLedgerTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}

	layouts := []string{
		"2006-01-02 15:04:05.000Z",
		"2006-01-02 15:04:05Z",
		time.RFC3339Nano,
		time.RFC3339,
	}

	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed
		}
	}

	return time.Time{}
}

// formatPoints renders an amount for a remark or a log line.
//
// Points are whole numbers, so there is no decimal part to render — but
// writing the amount into a remark through `strconv` keeps a future
// precision change from producing `%!d(float64=…)` in an audit trail.
func formatPoints(amount int64) string { return strconv.FormatInt(amount, 10) }
