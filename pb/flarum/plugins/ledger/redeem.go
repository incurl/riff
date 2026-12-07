package ledger

import (
	"context"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// The redemption workflow.
//
// A redemption is the ONLY way a member spends points, and it is the reason
// the freeze exists: the privilege and the payment are two different things,
// and a redemption must never leave one without the other.
//
//	1. FREEZE  — the value leaves the member's account and enters their
//	             escrow. A retried freeze returns the existing hold.
//	2. FULFIL  — the privilege is applied. It is applied INSIDE the same
//	             transaction as the commit, so a privilege that cannot be
//	             granted cannot leave the points spent.
//	3. COMMIT  — the escrowed value moves to the liability account.
//	             Or UNFREEZE — the value returns to the member.
//
// Step 2 and 3 are one transaction on purpose. The alternative — fulfil,
// then commit in a second transaction — has a window in which the privilege
// is granted and the points are still in escrow, and a crash there leaves a
// granted privilege nobody paid for. The alternative in the other order
// leaves points taken for a privilege that was never granted. Neither is
// acceptable for a system whose whole claim is that the ledger and the
// forum agree.

// PrivilegeCost is what one privilege costs, as the operator configured it.
//
// The costs live in the forum's settings rather than in a table because
// they are a handful of numbers an operator tunes, and a table would need
// an admin page this port does not build. The SETTINGS are declared by the
// plugin (so the admin portal shows them) and read here.
type PrivilegeCost struct {
	// Privilege is the privilege's key.
	Privilege string
	// Amount is what it costs, in whole points.
	Amount int64
	// Days is how long the entitlement lasts. Zero means PERMANENT.
	Days int
	// Enabled reports whether the privilege may be redeemed at all.
	Enabled bool
}

// The setting keys that carry a privilege's price and duration.
//
// They are exported because the settings-contract test names every key the
// plugin declares, and a key spelled out in two places is a key that can
// drift.
const (
	// SettingCostPinDiscussion is what pinning a discussion costs.
	SettingCostPinDiscussion = "riff-ledger.cost_pin_discussion"
	// SettingDaysPinDiscussion is how long a pin lasts.
	SettingDaysPinDiscussion = "riff-ledger.days_pin_discussion"
	// SettingCostCustomTitle is what a custom title costs.
	SettingCostCustomTitle = "riff-ledger.cost_custom_title"
	// SettingDaysCustomTitle is how long a custom title lasts.
	SettingDaysCustomTitle = "riff-ledger.days_custom_title"
	// SettingCostSignature is what unlocking a signature costs.
	SettingCostSignature = "riff-ledger.cost_signature"
	// SettingDaysSignature is how long a signature stays unlocked.
	SettingDaysSignature = "riff-ledger.days_signature"
	// SettingCostSpecialGroup is what the privileged group costs.
	SettingCostSpecialGroup = "riff-ledger.cost_special_group"
	// SettingDaysSpecialGroup is how long the privileged group lasts.
	SettingDaysSpecialGroup = "riff-ledger.days_special_group"
)

// privilegeCatalogue is the privileges this plugin can fulfil.
//
// Each entry names the SETTING that carries its cost and duration, so the
// catalogue is the single place that knows what a privilege IS, and the
// settings are what an operator changes.
var privilegeCatalogue = []struct {
	privilege   string
	costSetting string
	daysSetting string
}{
	{PrivilegePinDiscussion, SettingCostPinDiscussion, SettingDaysPinDiscussion},
	{PrivilegeCustomTitle, SettingCostCustomTitle, SettingDaysCustomTitle},
	{PrivilegeSignature, SettingCostSignature, SettingDaysSignature},
	{PrivilegeSpecialGroup, SettingCostSpecialGroup, SettingDaysSpecialGroup},
}

// knownPrivilege reports whether a privilege is one the plugin fulfils.
func knownPrivilege(privilege string) bool {
	for _, entry := range privilegeCatalogue {
		if entry.privilege == privilege {
			return true
		}
	}

	return false
}

// PrivilegeCosts reads the configured cost of every privilege.
//
// The defaults are deliberately high: a privilege nobody can afford is a
// privilege nobody can accidentally buy, and an operator who wants a cheap
// one lowers it. A zero cost would make the entitlement free, which is not
// a redemption at all.
func PrivilegeCosts(app core.App) ([]PrivilegeCost, error) {
	costs := make([]PrivilegeCost, 0, len(privilegeCatalogue))

	for _, entry := range privilegeCatalogue {
		amount, err := readIntSetting(app, entry.costSetting, defaultCostFor(entry.privilege))
		if err != nil {
			return nil, err
		}
		days, err := readIntSetting(app, entry.daysSetting, defaultDaysFor(entry.privilege))
		if err != nil {
			return nil, err
		}

		costs = append(costs, PrivilegeCost{
			Privilege: entry.privilege,
			Amount:    amount,
			Days:      int(days),
			// A privilege with no cost is not offered: an operator who
			// wants one free sets the cost to zero AND enables it, but a
			// zero cost by default would let any member grant themselves
			// every privilege on a fresh install.
			Enabled: amount > 0,
		})
	}

	return costs, nil
}

// defaultCostFor returns a privilege's default cost.
func defaultCostFor(privilege string) int64 {
	switch privilege {
	case PrivilegePinDiscussion:
		return 200
	case PrivilegeCustomTitle:
		return 500
	case PrivilegeSignature:
		return 300
	case PrivilegeSpecialGroup:
		return 1000
	default:
		return 0
	}
}

// defaultDaysFor returns a privilege's default duration in days. Zero
// means permanent.
func defaultDaysFor(privilege string) int64 {
	switch privilege {
	case PrivilegePinDiscussion:
		return 7
	case PrivilegeSpecialGroup:
		return 30
	default:
		// A custom title and a signature are PERMANENT: they do not lapse,
		// so they need no duration.
		return 0
	}
}

// RedeemRequest asks to buy a privilege.
type RedeemRequest struct {
	// UserID is the member redeeming.
	UserID string
	// Privilege is what they are buying.
	Privilege string
	// Value is the privilege's parameter — the title text, the discussion
	// to pin. Empty for a privilege that takes none.
	Value string
	// IdempotencyKey makes a retried redemption one redemption.
	IdempotencyKey string
	// OperatorType is who asked. A member's own redemption is
	// `user`; an administrator granting one is `admin`.
	OperatorType string
	// OperatorID is the account that asked.
	OperatorID string
	// Now is the clock, injectable for tests.
	Now time.Time
}

// RedeemResult is a completed redemption.
type RedeemResult struct {
	// Freeze is the hold, in its final state.
	Freeze FreezeRecord
	// EntitlementID is the row that records the privilege.
	EntitlementID string
	// TransactionID is the commit's transaction.
	TransactionID string
	// Duplicate reports that this key had already redeemed.
	Duplicate bool
}

// Redeem runs the whole workflow.
//
// The fulfilment and the commit are ONE transaction: a privilege that
// cannot be granted must not leave the points spent, and points that cannot
// be committed must not leave a privilege granted. Anything that fails
// before the commit leaves the freeze in place, and the expired-hold sweep
// returns it — which is the safety net, not the design.
//
// The entitlement is written FIRST inside the transaction, so the commit's
// transaction and the entitlement either both exist or neither does.
func (e *Engine) Redeem(ctx context.Context, app core.App, req RedeemRequest) (RedeemResult, error) {
	if !knownPrivilege(req.Privilege) {
		return RedeemResult{}, errors.Errorf("ledger: %q is not a privilege this forum offers", req.Privilege)
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return RedeemResult{}, ErrIdempotencyKeyRequired
	}
	if req.UserID == "" {
		return RedeemResult{}, errors.New("ledger: a redemption needs a member")
	}

	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}

	costs, err := PrivilegeCosts(app)
	if err != nil {
		return RedeemResult{}, err
	}

	var cost PrivilegeCost
	found := false
	for _, candidate := range costs {
		if candidate.Privilege == req.Privilege {
			cost = candidate
			found = true
			break
		}
	}
	if !found || !cost.Enabled {
		return RedeemResult{}, errors.Errorf("ledger: the %q privilege is not available for redemption", req.Privilege)
	}

	operatorType := req.OperatorType
	if operatorType == "" {
		operatorType = OperatorUser
	}

	// --- phase one: FREEZE --------------------------------------------
	//
	// The freeze is its own transaction: it must commit even if the
	// fulfilment later fails, because the value has to be HELD while the
	// privilege is attempted — that is the whole point of two phases.
	freeze, duplicate, err := e.Freeze(ctx, app, FreezeRequest{
		UserID:         req.UserID,
		Amount:         cost.Amount,
		BusinessOrder:  "redeem:" + req.IdempotencyKey,
		Privilege:      req.Privilege,
		IdempotencyKey: "redeem-freeze:" + req.IdempotencyKey,
		OperatorType:   operatorType,
		OperatorID:     req.OperatorID,
		Remark:         "points held for the " + req.Privilege + " redemption",
		Now:            now,
	})
	if err != nil {
		return RedeemResult{}, err
	}

	if duplicate {
		// The redemption had already been frozen. If it had also been
		// SETTLED, the freeze is no longer `frozen` and this is a repeat
		// of a completed redemption — which returns the completed result
		// rather than charging again.
		if freeze.Status != FreezeFrozen {
			return RedeemResult{
				Freeze:        freeze,
				TransactionID: freeze.SettleTx,
				Duplicate:     true,
			}, nil
		}
	}

	// --- phases two and three: FULFIL and COMMIT, together -------------
	var result RedeemResult

	err = app.RunInTransaction(func(txApp core.App) error {
		entitlementID, err := e.grantEntitlement(txApp, req, cost, freeze.FreezeSN, now)
		if err != nil {
			return err
		}

		committed, post, err := e.Commit(ctx, txApp, freeze.FreezeSN, req.OperatorID, operatorType,
			"the "+req.Privilege+" privilege was granted")
		if err != nil {
			return err
		}

		result = RedeemResult{
			Freeze:        committed,
			EntitlementID: entitlementID,
			TransactionID: post.TransactionID,
			Duplicate:     duplicate,
		}

		return nil
	})
	if err != nil {
		// The fulfilment or the commit failed, so the points are still
		// held. Release them NOW rather than waiting for the sweep: the
		// member asked for something they did not get, and holding their
		// points for thirty minutes afterwards would be a second failure.
		_, _, unfreezeErr := e.Unfreeze(ctx, app, freeze.FreezeSN, req.OperatorID, operatorType,
			"the redemption could not be completed")
		if unfreezeErr != nil {
			e.logger.Error("ledger: a failed redemption's hold could not be released",
				"freeze_sn", freeze.FreezeSN, "error", unfreezeErr.Error())
		}

		return RedeemResult{}, err
	}

	return result, nil
}

// grantEntitlement writes the row that records a granted privilege.
//
// The entitlement is what the forum's serializers read to decide whether a
// member may USE a privilege, so it is the observable half of a redemption.
func (e *Engine) grantEntitlement(app core.App, req RedeemRequest, cost PrivilegeCost, freezeSN string, now time.Time) (string, error) {
	collection, err := app.FindCollectionByNameOrId(e.entitlements)
	if err != nil {
		return "", errors.Wrapf(err, "ledger: the %q collection is missing", e.entitlements)
	}

	record := core.NewRecord(collection)
	record.Set("user", req.UserID)
	record.Set("privilege", req.Privilege)
	record.Set("value", req.Value)
	record.Set("freeze_sn", freezeSN)
	record.Set("active", true)

	if cost.Days > 0 {
		record.Set("expires_at", now.AddDate(0, 0, cost.Days))
	}

	if err := app.Save(record); err != nil {
		return "", errors.Wrapf(err, "ledger: the %q entitlement could not be written", req.Privilege)
	}

	return record.Id, nil
}

// Entitlement is one granted privilege.
type Entitlement struct {
	// ID is the row's id.
	ID string
	// UserID is the member.
	UserID string
	// Privilege is what was granted.
	Privilege string
	// Value is the privilege's parameter.
	Value string
	// FreezeSN is the hold that paid for it.
	FreezeSN string
	// ExpiresAt is when it lapses, zero when permanent.
	ExpiresAt time.Time
	// Active reports whether it may be used right now.
	Active bool
}

// ActiveEntitlements returns the privileges a member may use.
//
// An entitlement past its expiry is filtered OUT here rather than being
// marked inactive on a schedule: an expired row that a reader still sees as
// active is a privilege granted for free, and a sweep that updates the row
// is a second thing that has to run on time. The comparison is the truth.
func (e *Engine) ActiveEntitlements(app core.App, userID string, now time.Time) ([]Entitlement, error) {
	collection, err := app.FindCollectionByNameOrId(e.entitlements)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.entitlements)
	}

	records, err := app.FindRecordsByFilter(collection,
		"user = {:user} && active = true", "-created_at", 0, 0,
		map[string]any{"user": userID})
	if err != nil {
		return nil, errors.Wrap(err, "ledger: the entitlements could not be read")
	}

	active := make([]Entitlement, 0, len(records))
	for _, record := range records {
		entitlement := Entitlement{
			ID:        record.Id,
			UserID:    record.GetString("user"),
			Privilege: record.GetString("privilege"),
			Value:     record.GetString("value"),
			FreezeSN:  record.GetString("freeze_sn"),
			ExpiresAt: record.GetDateTime("expires_at").Time(),
			Active:    record.GetBool("active"),
		}

		// A zero expiry is PERMANENT (the column is empty), which is why
		// this compares against IsZero rather than against now.
		if !entitlement.ExpiresAt.IsZero() && !entitlement.ExpiresAt.After(now) {
			continue
		}

		active = append(active, entitlement)
	}

	return active, nil
}

// HasEntitlement reports whether a member may use a privilege.
func (e *Engine) HasEntitlement(app core.App, userID, privilege string, now time.Time) (bool, error) {
	entitlements, err := e.ActiveEntitlements(app, userID, now)
	if err != nil {
		return false, err
	}

	for _, entitlement := range entitlements {
		if entitlement.Privilege == privilege {
			return true, nil
		}
	}

	return false, nil
}
