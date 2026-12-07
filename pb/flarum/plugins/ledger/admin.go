package ledger

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// The administrator's financial operations.
//
// Every one of them requires a REMARK and writes an audit row. The remark
// requirement is enforced by [Engine.Audit], which refuses a row without
// one — so a handler that forgets to pass a reason produces an error rather
// than an unexplained adjustment.

// AdjustRequest is a manual increase or deduction for one member.
type AdjustRequest struct {
	// UserID is the member being adjusted.
	UserID string
	// Amount is POSITIVE, and the DIRECTION is named by `Deduct`: an
	// administrator's mistake is far more likely to be a sign than a
	// digit, so the API never accepts a negative number to mean "take".
	Amount int64
	// Deduct takes points away instead of giving them.
	Deduct bool
	// Remark is the REQUIRED reason.
	Remark string
	// OperatorID and OperatorName identify the administrator.
	OperatorID   string
	OperatorName string
	// IdempotencyKey makes a retried adjustment one adjustment.
	IdempotencyKey string
	// Now is the clock, injectable for tests.
	Now time.Time
}

// AdjustResult is a completed adjustment.
type AdjustResult struct {
	// TransactionID is the ledger row.
	TransactionID string
	// Balance is the member's balance afterwards.
	Balance int64
	// Duplicate reports that this key had already been applied.
	Duplicate bool
	// AuditID is the audit row.
	AuditID string
}

// Adjust credits or debits one member's account.
//
// A DEDUCTION that exceeds the member's balance is REFUSED rather than
// taking them negative: a negative balance would be a liability the forum
// cannot collect, and the member could then spend value they do not have.
// An administrator who wants to remove more than a member holds reverses the
// earlier credits instead.
//
// The adjustment and its audit row are written in ONE transaction, so a
// crash between them cannot leave value moved with no record of why.
func (e *Engine) Adjust(ctx context.Context, app core.App, req AdjustRequest) (AdjustResult, error) {
	if strings.TrimSpace(req.Remark) == "" {
		return AdjustResult{}, ErrRemarkRequired
	}
	if req.UserID == "" {
		return AdjustResult{}, errors.New("ledger: an adjustment needs a member")
	}
	if req.Amount <= 0 {
		return AdjustResult{}, ErrAmountNotPositive
	}
	if req.Amount > MaxAmount {
		return AdjustResult{}, ErrAmountTooLarge
	}
	if req.OperatorID == "" {
		return AdjustResult{}, errors.New("ledger: an adjustment needs an operator")
	}

	key := req.IdempotencyKey
	if strings.TrimSpace(key) == "" {
		return AdjustResult{}, ErrIdempotencyKeyRequired
	}

	var result AdjustResult

	err := app.RunInTransaction(func(txApp core.App) error {
		userAccount, err := ensureUserAccount(txApp, e.accounts, req.UserID, AccountUser)
		if err != nil {
			return err
		}

		// A credit comes from the COMPENSATION account (an operator's
		// manual issuance is compensation, not an activity reward), and a
		// deduction goes to the PENALTY account. The two legs are named
		// once here rather than assigned in branches, so the direction is
		// decided in one place and cannot be half-applied.
		systemCode := AccountCompensation
		if req.Deduct {
			systemCode = AccountPenalty
		}

		systemAccount, err := ensureSystemAccount(txApp, e.accounts, systemCode)
		if err != nil {
			return err
		}

		from, to := systemAccount.Id, userAccount.Id
		if req.Deduct {
			from, to = userAccount.Id, systemAccount.Id
		}

		direction := "credited"
		if req.Deduct {
			direction = "deducted"
		}

		post, err := e.Post(ctx, txApp, PostRequest{
			IdempotencyKey:   "adjust:" + key,
			EventID:          "adjust:" + req.UserID + ":" + key,
			From:             from,
			To:               to,
			Amount:           req.Amount,
			ActionType:       ActionAdminAdjust,
			BusinessTargetID: req.UserID,
			OperatorType:     OperatorAdmin,
			OperatorID:       req.OperatorID,
			Remark:           req.Remark,
		})
		if err != nil {
			return err
		}

		audit, err := e.Audit(txApp, AuditRequest{
			Action:         AuditAdjust,
			OperatorID:     req.OperatorID,
			OperatorName:   req.OperatorName,
			TargetID:       req.UserID,
			TargetType:     "user",
			Remark:         req.Remark,
			TransactionIDs: []string{post.TransactionID},
			Detail: map[string]any{
				"amount":      req.Amount,
				"direction":   direction,
				"balance":     post.ToBalance,
				"duplicate":   post.Duplicate,
				"account_id":  userAccount.Id,
				"operator_id": req.OperatorID,
			},
		})
		if err != nil {
			return err
		}

		balance := post.ToBalance
		if req.Deduct {
			balance = post.FromBalance
		}

		result = AdjustResult{
			TransactionID: post.TransactionID,
			Balance:       balance,
			Duplicate:     post.Duplicate,
			AuditID:       audit.ID,
		}

		return nil
	})
	if err != nil {
		return AdjustResult{}, err
	}

	return result, nil
}

// BatchAdjustRequest adjusts several members in one operation.
type BatchAdjustRequest struct {
	// UserIDs are the members.
	UserIDs []string
	// Amount is positive; `Deduct` names the direction.
	Amount int64
	Deduct bool
	// Remark is the REQUIRED reason, applied to every member.
	Remark string
	// OperatorID and OperatorName identify the administrator.
	OperatorID   string
	OperatorName string
	// BatchKey makes a retried batch one batch.
	BatchKey string
	// Now is the clock, injectable for tests.
	Now time.Time
}

// BatchResult reports what a batch did.
type BatchResult struct {
	// Adjusted is how many members were adjusted.
	Adjusted int
	// Failed names the members that could not be, with the reason.
	Failed []BatchFailure
	// AuditID is the batch's audit row.
	AuditID string
	// TransactionIDs are the ledger rows the batch produced.
	TransactionIDs []string
}

// BatchFailure is one member a batch could not adjust.
type BatchFailure struct {
	// UserID is the member.
	UserID string
	// Reason says why.
	Reason string
}

// BatchAdjust adjusts several members.
//
// The members are adjusted INDEPENDENTLY: one member who cannot be deducted
// from (because they do not hold enough) does not stop the others, and the
// failures are REPORTED rather than swallowed. A batch that silently skipped
// somebody would leave an administrator believing an adjustment had been
// applied when it had not.
//
// The audit row is written ONCE for the batch, naming every transaction it
// produced and every member it could not adjust.
func (e *Engine) BatchAdjust(ctx context.Context, app core.App, req BatchAdjustRequest) (BatchResult, error) {
	if strings.TrimSpace(req.Remark) == "" {
		return BatchResult{}, ErrRemarkRequired
	}
	if len(req.UserIDs) == 0 {
		return BatchResult{}, errors.New("ledger: a batch needs at least one member")
	}
	if req.OperatorID == "" {
		return BatchResult{}, errors.New("ledger: a batch needs an operator")
	}
	if strings.TrimSpace(req.BatchKey) == "" {
		return BatchResult{}, ErrIdempotencyKeyRequired
	}

	result := BatchResult{Failed: []BatchFailure{}}

	for _, userID := range req.UserIDs {
		adjusted, err := e.Adjust(ctx, app, AdjustRequest{
			UserID:         userID,
			Amount:         req.Amount,
			Deduct:         req.Deduct,
			Remark:         req.Remark,
			OperatorID:     req.OperatorID,
			OperatorName:   req.OperatorName,
			IdempotencyKey: req.BatchKey + ":" + userID,
			Now:            req.Now,
		})
		if err != nil {
			result.Failed = append(result.Failed, BatchFailure{UserID: userID, Reason: err.Error()})
			continue
		}

		result.Adjusted++
		result.TransactionIDs = append(result.TransactionIDs, adjusted.TransactionID)
	}

	audit, err := e.Audit(app, AuditRequest{
		Action:         AuditBatchAdjust,
		OperatorID:     req.OperatorID,
		OperatorName:   req.OperatorName,
		TargetType:     "user",
		Remark:         req.Remark,
		TransactionIDs: result.TransactionIDs,
		Detail: map[string]any{
			"amount":     req.Amount,
			"direction":  directionName(req.Deduct),
			"requested":  len(req.UserIDs),
			"adjusted":   result.Adjusted,
			"failed":     result.Failed,
			"batch_key":  req.BatchKey,
			"member_ids": req.UserIDs,
		},
	})
	if err != nil {
		return result, err
	}
	result.AuditID = audit.ID

	return result, nil
}

// directionName renders a direction for an audit detail.
func directionName(deduct bool) string {
	if deduct {
		return "deduct"
	}

	return "credit"
}

// ForceFreezeRequest is an administrator's mandatory hold.
type ForceFreezeRequest struct {
	// UserID is the member whose points are held.
	UserID string
	// Amount is how much to hold.
	Amount int64
	// Reason is the REQUIRED reason.
	Reason string
	// OperatorID and OperatorName identify the administrator.
	OperatorID   string
	OperatorName string
	// IdempotencyKey makes a retried hold one hold.
	IdempotencyKey string
	// TTL overrides the default hold duration.
	TTL time.Duration
	// Now is the clock, injectable for tests.
	Now time.Time
}

// ForceFreeze holds a member's points on an administrator's authority.
//
// It is the same two-phase machinery a redemption uses, so a forced hold is
// auditable and reversible in exactly the same way: an administrator
// releases it with the serial, and the member's balance is made whole by a
// real transaction rather than by editing a column.
func (e *Engine) ForceFreeze(ctx context.Context, app core.App, req ForceFreezeRequest) (FreezeRecord, string, error) {
	if strings.TrimSpace(req.Reason) == "" {
		return FreezeRecord{}, "", ErrRemarkRequired
	}
	if req.OperatorID == "" {
		return FreezeRecord{}, "", errors.New("ledger: a forced freeze needs an operator")
	}

	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}

	freeze, _, err := e.Freeze(ctx, app, FreezeRequest{
		UserID:         req.UserID,
		Amount:         req.Amount,
		BusinessOrder:  "admin-hold:" + req.IdempotencyKey,
		IdempotencyKey: "admin-freeze:" + req.IdempotencyKey,
		OperatorType:   OperatorAdmin,
		OperatorID:     req.OperatorID,
		Remark:         req.Reason,
		TTL:            req.TTL,
		Now:            now,
	})
	if err != nil {
		return FreezeRecord{}, "", err
	}

	audit, err := e.Audit(app, AuditRequest{
		Action:         AuditFreeze,
		OperatorID:     req.OperatorID,
		OperatorName:   req.OperatorName,
		TargetID:       req.UserID,
		TargetType:     "user",
		Remark:         req.Reason,
		TransactionIDs: []string{freeze.FreezeTx},
		Detail: map[string]any{
			"amount":    req.Amount,
			"freeze_sn": freeze.FreezeSN,
			"expires":   freeze.ExpiresAt,
		},
	})
	if err != nil {
		return freeze, "", err
	}

	return freeze, audit.ID, nil
}

// ForceUnfreeze releases an administrator's hold.
func (e *Engine) ForceUnfreeze(ctx context.Context, app core.App, freezeSN, operatorID, operatorName, reason string) (FreezeRecord, string, error) {
	if strings.TrimSpace(reason) == "" {
		return FreezeRecord{}, "", ErrRemarkRequired
	}
	if operatorID == "" {
		return FreezeRecord{}, "", errors.New("ledger: a forced release needs an operator")
	}

	released, post, err := e.Unfreeze(ctx, app, freezeSN, operatorID, OperatorAdmin, reason)
	if err != nil {
		return FreezeRecord{}, "", err
	}

	audit, err := e.Audit(app, AuditRequest{
		Action:         AuditUnfreeze,
		OperatorID:     operatorID,
		OperatorName:   operatorName,
		TargetID:       released.UserID,
		TargetType:     "user",
		Remark:         reason,
		TransactionIDs: []string{post.TransactionID},
		Detail: map[string]any{
			"amount":    released.Amount,
			"freeze_sn": freezeSN,
		},
	})
	if err != nil {
		return released, "", err
	}

	return released, audit.ID, nil
}

// readIntSetting reads a forum setting as an integer.
func readIntSetting(app core.App, key string, fallback int64) (int64, error) {
	raw, err := readForumSetting(app, key)
	if err != nil || raw == "" {
		return fallback, nil //nolint:nilerr // an unset setting falls back
	}

	var value int64
	if _, err := fmtSscan(raw, &value); err != nil {
		// A malformed value falls back rather than failing the request: a
		// typo in one setting must not make the whole ledger unusable. The
		// fallback is the documented default, so the forum keeps working
		// with the economy the operator was told it would have.
		return fallback, nil //nolint:nilerr // a malformed setting falls back
	}

	return value, nil
}
