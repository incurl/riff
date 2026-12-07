package ledger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// The two-phase point consumption workflow.
//
// A redemption is FREEZE → COMMIT or FREEZE → UNFREEZE, and the phases are
// not a formality: they are what makes a failed privilege cost nothing.
//
// # Why the freeze MOVES value
//
// A freeze could be a flag on the account ("this much is held"), but a flag
// is not double-entry — the held value would exist nowhere, and the
// platform total would disagree with the sum of the accounts. So a freeze
// is a real transaction: the value leaves the member's point account and
// arrives in their ESCROW account, which is a per-member system-side account.
//
// A per-member escrow rather than one shared account is what makes a commit
// safe: with a shared escrow, one member's commit could spend value frozen
// for another, and the ledger would balance while the members' money was
// wrong.
//
// # Why the freeze row is mutable
//
// The transactions are immutable; the freeze row is not, because its whole
// purpose is to record which phase a redemption reached. Its final state IS
// the audit trail, and the transactions it names remain the record of value.

// DefaultFreezeTTL is how long a hold lapses if nothing settles it.
//
// An expired freeze is released by the reconciliation cron, so a redemption
// that never reaches phase two cannot hold a member's points forever. It is
// generous enough for a slow privilege fulfilment and short enough that a
// stuck redemption does not strand value for a day.
const DefaultFreezeTTL = 30 * time.Minute

// FreezeRequest asks to hold value for a redemption.
type FreezeRequest struct {
	// UserID is the member whose points are held.
	UserID string
	// Amount is how much to hold, in whole points.
	Amount int64
	// BusinessOrder names the order the hold belongs to.
	BusinessOrder string
	// Privilege is what the hold is FOR, so a commit knows what to fulfil.
	Privilege string
	// IdempotencyKey makes a retried freeze return the existing hold
	// instead of holding the value twice.
	IdempotencyKey string
	// TTL overrides [DefaultFreezeTTL]. Zero means the default.
	TTL time.Duration
	// OperatorType and OperatorID record who asked.
	OperatorType string
	OperatorID   string
	// Remark is the human-readable reason.
	Remark string
	// Now is the clock, injectable for tests.
	Now time.Time
}

// FreezeRecord is a hold, as a read path returns it.
type FreezeRecord struct {
	// ID is the freeze row's id.
	ID string
	// FreezeSN is the serial a caller quotes to commit or unfreeze.
	FreezeSN string
	// UserID is the member.
	UserID string
	// AccountID is the member's point account.
	AccountID string
	// Amount is the held value.
	Amount int64
	// BusinessOrder is the order the hold belongs to.
	BusinessOrder string
	// Privilege is what the hold is for.
	Privilege string
	// Status is the phase the hold reached.
	Status string
	// ExpiresAt is when the hold lapses.
	ExpiresAt time.Time
	// FreezeTx and SettleTx are the transactions each phase produced.
	FreezeTx  string
	SettleTx  string
	Remark    string
	CreatedAt time.Time
}

// freezeFromRecord projects a freeze row.
func freezeFromRecord(record *core.Record) FreezeRecord {
	return FreezeRecord{
		ID:            record.Id,
		FreezeSN:      record.GetString("freeze_sn"),
		UserID:        record.GetString("user"),
		AccountID:     record.GetString("account"),
		Amount:        int64(record.GetInt("amount")),
		BusinessOrder: record.GetString("business_order"),
		Privilege:     record.GetString("privilege"),
		Status:        record.GetString("status"),
		ExpiresAt:     record.GetDateTime("expires_at").Time(),
		FreezeTx:      record.GetString("freeze_tx"),
		SettleTx:      record.GetString("settle_tx"),
		Remark:        record.GetString("remark"),
		CreatedAt:     record.GetDateTime("created_at").Time(),
	}
}

// Freeze holds value in escrow (phase one).
//
// The hold and its transaction are written in ONE transaction, so a crash
// between them cannot leave a freeze row with no value behind it or a
// movement with no record of why.
//
// A retried freeze with the same idempotency key returns the EXISTING hold
// with `Duplicate` set: holding a member's points twice for one order would
// be a way to lose their balance to a retry.
func (e *Engine) Freeze(ctx context.Context, app core.App, req FreezeRequest) (FreezeRecord, bool, error) {
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return FreezeRecord{}, false, ErrIdempotencyKeyRequired
	}
	if req.Amount <= 0 {
		return FreezeRecord{}, false, ErrAmountNotPositive
	}
	if req.Amount > MaxAmount {
		return FreezeRecord{}, false, ErrAmountTooLarge
	}
	if req.UserID == "" {
		return FreezeRecord{}, false, errors.New("ledger: a freeze needs a member")
	}
	if strings.TrimSpace(req.BusinessOrder) == "" {
		return FreezeRecord{}, false, errors.New("ledger: a freeze needs a business order to belong to")
	}

	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}

	ttl := req.TTL
	if ttl <= 0 {
		ttl = DefaultFreezeTTL
	}

	operatorType := req.OperatorType
	if operatorType == "" {
		operatorType = OperatorUser
	}

	var record FreezeRecord
	duplicate := false

	err := app.RunInTransaction(func(txApp core.App) error {
		// A retried freeze returns the existing hold.
		if existing, err := e.freezeByIdempotencyKey(txApp, req.IdempotencyKey); err == nil && existing != nil {
			record = freezeFromRecord(existing)
			duplicate = true
			return nil
		}

		userAccount, err := ensureUserAccount(txApp, e.accounts, req.UserID, AccountUser)
		if err != nil {
			return err
		}
		escrowAccount, err := ensureUserAccount(txApp, e.accounts, req.UserID, AccountEscrow)
		if err != nil {
			return err
		}

		// The available balance is read FROM THE LEDGER. A frozen amount is
		// already OUT of the point account, so this is exactly "what can
		// still be spent" — no separate subtraction, and no way for the
		// two numbers to drift.
		available, err := e.balanceFromLedger(txApp, userAccount.Id)
		if err != nil {
			return err
		}
		if available < req.Amount {
			return errors.Wrapf(ErrInsufficientFunds,
				"the member holds %d and the freeze needs %d", available, req.Amount)
		}

		serial, err := newFreezeSerial()
		if err != nil {
			return err
		}

		collection, err := txApp.FindCollectionByNameOrId(e.freezes)
		if err != nil {
			return errors.Wrapf(err, "ledger: the %q collection is missing", e.freezes)
		}

		freezeRow := core.NewRecord(collection)
		freezeRow.Set("freeze_sn", serial)
		freezeRow.Set("account", userAccount.Id)
		freezeRow.Set("user", req.UserID)
		freezeRow.Set("amount", req.Amount)
		freezeRow.Set("business_order", req.BusinessOrder)
		freezeRow.Set("privilege", req.Privilege)
		freezeRow.Set("idempotency_key", req.IdempotencyKey)
		freezeRow.Set("expires_at", now.Add(ttl))
		freezeRow.Set("status", FreezeFrozen)
		freezeRow.Set("remark", req.Remark)

		if err := txApp.Save(freezeRow); err != nil {
			// A concurrent request may have taken the same idempotency
			// key. The unique index decides, and the loser reads the
			// winner's hold rather than holding the value twice.
			if existing, findErr := e.freezeByIdempotencyKey(txApp, req.IdempotencyKey); findErr == nil && existing != nil {
				record = freezeFromRecord(existing)
				duplicate = true
				return nil
			}
			return errors.Wrap(err, "ledger: the freeze row could not be written")
		}

		// The movement itself, through the one writer.
		result, err := e.Post(ctx, txApp, PostRequest{
			IdempotencyKey:   "freeze:" + req.IdempotencyKey,
			EventID:          "freeze:" + serial,
			From:             userAccount.Id,
			To:               escrowAccount.Id,
			Amount:           req.Amount,
			ActionType:       ActionFreeze,
			BusinessTargetID: req.BusinessOrder,
			OperatorType:     operatorType,
			OperatorID:       req.OperatorID,
			Remark:           firstNonEmpty(req.Remark, "points frozen for "+req.BusinessOrder),
		})
		if err != nil {
			return err
		}

		freezeRow.Set("freeze_tx", result.TransactionID)
		if err := txApp.Save(freezeRow); err != nil {
			return errors.Wrap(err, "ledger: the freeze row could not record its transaction")
		}

		record = freezeFromRecord(freezeRow)

		return nil
	})
	if err != nil {
		return FreezeRecord{}, false, err
	}

	return record, duplicate, nil
}

// Commit settles a hold (phase two, success).
//
// The escrowed value moves to the LIABILITY account, which is where spent
// points go. The freeze row's status becomes `committed`, and the row keeps
// both transaction ids so an auditor can walk the whole movement.
//
// A hold that is not `frozen` — already committed, already released, or
// expired — is refused rather than settled twice.
func (e *Engine) Commit(ctx context.Context, app core.App, freezeSN, operatorID, operatorType, remark string) (FreezeRecord, PostResult, error) {
	return e.settleHold(ctx, app, freezeSN, FreezeCommitted, AccountLiability, ActionFreezeCommit,
		operatorID, operatorType, remark)
}

// Unfreeze releases a hold (phase two, failure or timeout).
//
// The escrowed value returns to the member's point account. The member's
// balance is made whole, and the platform total does not change — which is
// the property the freeze-as-a-movement design buys.
func (e *Engine) Unfreeze(ctx context.Context, app core.App, freezeSN, operatorID, operatorType, remark string) (FreezeRecord, PostResult, error) {
	return e.settleHold(ctx, app, freezeSN, FreezeUnfrozen, AccountUser, ActionUnfreeze,
		operatorID, operatorType, remark)
}

// settleHold is the shared phase-two path.
//
// It is one function for both outcomes because the two differ in exactly two
// values — the destination account and the action type — and a second copy
// of the "is this hold still frozen?" check is a check that can drift.
func (e *Engine) settleHold(
	ctx context.Context,
	app core.App,
	freezeSN, finalStatus, destinationCode, actionType, operatorID, operatorType, remark string,
) (FreezeRecord, PostResult, error) {
	if strings.TrimSpace(freezeSN) == "" {
		return FreezeRecord{}, PostResult{}, errors.New("ledger: a freeze serial is required")
	}

	if operatorType == "" {
		operatorType = OperatorSystem
	}

	var record FreezeRecord
	var result PostResult

	err := app.RunInTransaction(func(txApp core.App) error {
		freezeRow, err := e.freezeBySerial(txApp, freezeSN)
		if err != nil {
			return err
		}
		if freezeRow == nil {
			return errors.Wrapf(ErrAccountNotFound, "freeze %q", freezeSN)
		}

		// A hold settles ONCE. Committing an already-committed hold would
		// spend the member's points twice, and releasing an already-released
		// one would hand them points they never lost.
		if freezeRow.GetString("status") != FreezeFrozen {
			return errors.Errorf("ledger: the freeze %q is already %s", freezeSN, freezeRow.GetString("status"))
		}

		userID := freezeRow.GetString("user")
		amount := int64(freezeRow.GetInt("amount"))

		escrowAccount, err := ensureUserAccount(txApp, e.accounts, userID, AccountEscrow)
		if err != nil {
			return err
		}

		// The destination is either the member's own point account (an
		// unfreeze) or the forum's liability account (a commit).
		var destination *core.Record
		if destinationCode == AccountUser {
			destination, err = ensureUserAccount(txApp, e.accounts, userID, AccountUser)
		} else {
			destination, err = ensureSystemAccount(txApp, e.accounts, destinationCode)
		}
		if err != nil {
			return err
		}

		// The escrow must still HOLD the value. If it does not, the freeze
		// was already settled by a path that did not update the row, and
		// settling again would move value the escrow does not have.
		escrowBalance, err := e.balanceFromLedger(txApp, escrowAccount.Id)
		if err != nil {
			return err
		}
		if escrowBalance < amount {
			return errors.Errorf(
				"ledger: the escrow of freeze %q holds %d but the settlement needs %d",
				freezeSN, escrowBalance, amount)
		}

		result, err = e.Post(ctx, txApp, PostRequest{
			// The key is derived from the serial AND the outcome, so a hold
			// can be committed and (in a bug) unfrozen without the second
			// attempt colliding with the first — the guard above is what
			// actually prevents it; this only keeps the keys distinct.
			IdempotencyKey:   actionType + ":" + freezeSN,
			EventID:          "settle:" + freezeSN,
			From:             escrowAccount.Id,
			To:               destination.Id,
			Amount:           amount,
			ActionType:       actionType,
			BusinessTargetID: freezeRow.GetString("business_order"),
			OperatorType:     operatorType,
			OperatorID:       operatorID,
			Remark:           firstNonEmpty(remark, "freeze "+freezeSN+" settled as "+finalStatus),
		})
		if err != nil {
			return err
		}

		freezeRow.Set("status", finalStatus)
		freezeRow.Set("settle_tx", result.TransactionID)
		if remark != "" {
			freezeRow.Set("remark", remark)
		}
		if err := txApp.Save(freezeRow); err != nil {
			return errors.Wrap(err, "ledger: the freeze row could not record its settlement")
		}

		record = freezeFromRecord(freezeRow)

		return nil
	})
	if err != nil {
		return FreezeRecord{}, PostResult{}, err
	}

	return record, result, nil
}

// ReleaseExpired unfreezes every hold whose deadline has passed.
//
// It is what stops a redemption that never reached phase two from holding a
// member's points forever, and it is IDEMPOTENT: a hold already settled is
// skipped, so running it twice in a row is harmless.
//
// The sweep is bounded by a limit so one run on a large instance does not
// hold a transaction open across thousands of rows — a 256 MB machine has
// no memory to spare for a result set that size.
func (e *Engine) ReleaseExpired(ctx context.Context, app core.App, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}

	collection, err := app.FindCollectionByNameOrId(e.freezes)
	if err != nil {
		return 0, errors.Wrapf(err, "ledger: the %q collection is missing", e.freezes)
	}

	records, err := app.FindRecordsByFilter(collection,
		"status = {:status} && expires_at <= {:now}",
		"expires_at", limit, 0,
		map[string]any{
			"status": FreezeFrozen,
			"now":    now.UTC().Format("2006-01-02 15:04:05.000Z"),
		})
	if err != nil {
		return 0, errors.Wrap(err, "ledger: the expired freezes could not be read")
	}

	released := 0
	for _, record := range records {
		serial := record.GetString("freeze_sn")
		_, _, releaseErr := e.Unfreeze(ctx, app, serial, "", OperatorSystem,
			"the freeze expired before it was settled")
		if releaseErr != nil {
			// One hold that cannot be released must not stop the sweep:
			// the others are still expired and still hold value.
			e.logger.Warn("ledger: an expired freeze could not be released",
				"freeze_sn", serial, "error", releaseErr.Error())
			continue
		}
		released++
	}

	return released, nil
}

// ListFreezes returns a member's holds, newest first.
func (e *Engine) ListFreezes(app core.App, userID, status string, limit, offset int) ([]FreezeRecord, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	collection, err := app.FindCollectionByNameOrId(e.freezes)
	if err != nil {
		return nil, 0, errors.Wrapf(err, "ledger: the %q collection is missing", e.freezes)
	}

	filter := "user = {:user}"
	params := map[string]any{"user": userID}
	if status != "" {
		filter += " && status = {:status}"
		params["status"] = status
	}

	records, err := app.FindRecordsByFilter(collection, filter, "-created_at", limit, offset, params)
	if err != nil {
		return nil, 0, errors.Wrap(err, "ledger: the freezes could not be read")
	}

	out := make([]FreezeRecord, 0, len(records))
	for _, record := range records {
		out = append(out, freezeFromRecord(record))
	}

	total, err := app.CountRecords(collection, dbxFreezeFilter(userID, status))
	if err != nil {
		return nil, 0, errors.Wrap(err, "ledger: the freezes could not be counted")
	}

	return out, int(total), nil
}

// freezeBySerial reads a hold by its serial.
func (e *Engine) freezeBySerial(app core.App, serial string) (*core.Record, error) {
	collection, err := app.FindCollectionByNameOrId(e.freezes)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.freezes)
	}

	record, err := app.FindFirstRecordByFilter(collection, "freeze_sn = {:sn}",
		map[string]any{"sn": serial})
	if err != nil {
		return nil, nil //nolint:nilerr // a missing freeze is the caller's 404, not an error
	}

	return record, nil
}

// freezeByIdempotencyKey reads a hold by the key that created it.
func (e *Engine) freezeByIdempotencyKey(app core.App, key string) (*core.Record, error) {
	collection, err := app.FindCollectionByNameOrId(e.freezes)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.freezes)
	}

	record, err := app.FindFirstRecordByFilter(collection, "idempotency_key = {:key}",
		map[string]any{"key": key})
	if err != nil {
		return nil, nil //nolint:nilerr // a first freeze has no row yet
	}

	return record, nil
}

// newFreezeSerial returns a fresh serial.
//
// It is random rather than sequential because a serial is a CAPABILITY: a
// caller that can quote one can commit the hold it names. A guessable
// sequence would let one member commit another's freeze.
func newFreezeSerial() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", errors.Wrap(err, "ledger: a freeze serial could not be generated")
	}

	return "frz_" + hex.EncodeToString(buf), nil
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}

	return ""
}

// dbxFreezeFilter builds the COUNT-side spelling of the freezes filter.
//
// `CountRecords` takes a dbx EXPRESSION whose text goes to the driver as
// written, while `FindRecordsByFilter` parses PocketBase's filter grammar —
// so the two halves of one listing speak different dialects and a clause
// written for one fails in the other (a `&&` in a dbx expression reaches
// SQLite as `WHERE user = ? && status = ?` and errors). This builds the
// dbx form so the two halves cannot disagree.
func dbxFreezeFilter(userID, status string) dbx.Expression {
	conditions := []dbx.Expression{dbx.HashExp{"user": userID}}
	if status != "" {
		conditions = append(conditions, dbx.HashExp{"status": status})
	}

	return dbx.And(conditions...)
}
