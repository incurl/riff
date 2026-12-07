package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// The rule layer.
//
// A rule decides whether an event settles and for how much. It is the
// operator's lever over the economy and the plugin's anti-brush mechanism,
// and it answers FOUR questions before any value moves:
//
//  1. is the action enabled?
//  2. is this member's group excluded from it?
//  3. has the member hit the per-day COUNT limit or the COOLDOWN?
//  4. would this settlement push the member past the per-day AMOUNT limit?
//
// The last two are different limits and both are needed: a cooldown alone
// still earns every second, and a daily count alone still earns a large
// amount a few times. A rule with neither is a rule an account can farm.

// Rule is one configured settlement rule.
type Rule struct {
	// ID is the rule row's id.
	ID string
	// ActionType is the event the rule settles.
	ActionType string
	// Enabled reports whether the rule settles at all.
	Enabled bool
	// Amount is what one settlement moves, in whole points. It is positive
	// for a reward and the DEDUCTION rules carry a positive amount too:
	// the direction is decided by the rule's kind, not by a sign, so a
	// deduction cannot be configured into a reward by a typo.
	Amount int64
	// DailyLimit is how many times the action may settle for one member
	// per day. ZERO MEANS UNLIMITED.
	DailyLimit int
	// CooldownSeconds is the minimum gap between two settlements of this
	// action for one member. ZERO MEANS NO COOLDOWN.
	CooldownSeconds int
	// DailyAmountLimit is the most this action may move for one member per
	// day. ZERO MEANS UNLIMITED.
	DailyAmountLimit int64
	// ExcludedGroups are the group ids the rule does not apply to.
	ExcludedGroups []string
	// Remark is the operator's note.
	Remark string
}

// ruleFromRecord projects a rule row.
//
// The `excluded_groups` column is a PocketBase JSON field, so a stored value
// arrives as `types.JSONRaw` (raw JSON bytes) rather than as a Go slice. A
// reader that only handled the slice would read EVERY rule as excluding
// nobody, and the operator's exclusion would silently do nothing — so every
// shape the column can arrive as is decoded here.
func ruleFromRecord(record *core.Record) Rule {
	rule := Rule{
		ID:               record.Id,
		ActionType:       record.GetString("action_type"),
		Enabled:          record.GetBool("enabled"),
		Amount:           int64(record.GetInt("amount")),
		DailyLimit:       record.GetInt("daily_limit"),
		CooldownSeconds:  record.GetInt("cooldown_seconds"),
		DailyAmountLimit: int64(record.GetInt("daily_amount_limit")),
		Remark:           record.GetString("remark"),
	}

	switch value := record.Get("excluded_groups").(type) {
	case types.JSONRaw:
		_ = json.Unmarshal(value, &rule.ExcludedGroups)
	case []byte:
		_ = json.Unmarshal(value, &rule.ExcludedGroups)
	case string:
		_ = json.Unmarshal([]byte(value), &rule.ExcludedGroups)
	case []string:
		rule.ExcludedGroups = value
	case []any:
		for _, item := range value {
			if group, ok := item.(string); ok {
				rule.ExcludedGroups = append(rule.ExcludedGroups, group)
			}
		}
	default:
		// An unreadable shape excludes nobody, which is the conservative
		// reading for a rule the operator has not been able to configure.
		rule.ExcludedGroups = nil
	}

	return rule
}

// findRule reads the rule for an action.
//
// A missing rule is not an error: an action with no rule does not settle,
// which is how an operator turns one off without deleting its history.
func (e *Engine) findRule(app core.App, actionType string) (Rule, bool, error) {
	collection, err := app.FindCollectionByNameOrId(e.rules)
	if err != nil {
		return Rule{}, false, errors.Wrapf(err, "ledger: the %q collection is missing", e.rules)
	}

	record, err := app.FindFirstRecordByFilter(collection, "action_type = {:action}",
		map[string]any{"action": actionType})
	if err != nil || record == nil {
		return Rule{}, false, nil //nolint:nilerr // an action with no rule does not settle
	}

	return ruleFromRecord(record), true, nil
}

// SettlementDecision is the rule layer's verdict.
//
// It is returned even when the settlement is refused, because a refusal
// that says WHY is what an operator needs when a member reports "I posted
// and got nothing" — and a silent skip is indistinguishable from a bug.
type SettlementDecision struct {
	// Allowed reports whether the settlement may proceed.
	Allowed bool
	// Reason names why it may not, empty when it may.
	Reason string
	// Amount is the amount to move, which is the rule's amount (possibly
	// reduced by the daily amount limit's remaining room).
	Amount int64
}

// ruleRefusal builds a refusal with a reason.
func ruleRefusal(reason string) SettlementDecision {
	return SettlementDecision{Allowed: false, Reason: reason}
}

// Decide answers whether an event may settle for a member, and for how
// much.
//
// The checks run in the order that fails fastest: a disabled rule and an
// excluded group cost nothing, and the two daily limits each need one
// aggregate over the member's day.
//
// `now` is a parameter rather than `time.Now()` so the day boundary and the
// cooldown are testable, and so the cron and the event path agree on what
// "today" means.
func (e *Engine) Decide(app core.App, actionType, userID string, groupIDs []string, now time.Time) (SettlementDecision, error) {
	// The instance-wide switch comes first: an operator who turned the
	// ledger off wants NOTHING to settle, whatever the individual rules say.
	// A per-rule `enabled` flag cannot express that, because a rule an
	// operator left on would keep paying.
	enabled, err := readIntSetting(app, SettingLedgerEnabled, 1)
	if err != nil {
		return SettlementDecision{}, err
	}
	if enabled == 0 {
		return ruleRefusal("the points ledger is switched off for this forum"), nil
	}

	rule, found, err := e.findRule(app, actionType)
	if err != nil {
		return SettlementDecision{}, err
	}
	if !found {
		return ruleRefusal("no rule is configured for this action"), nil
	}
	if !rule.Enabled {
		return ruleRefusal("the rule for this action is disabled"), nil
	}
	if rule.Amount <= 0 {
		// A rule worth nothing settles nothing. Allowing it through would
		// write a zero-amount row the ledger refuses anyway, and the
		// failure would surface as an internal error rather than as the
		// configuration problem it is.
		return ruleRefusal("the rule for this action is worth zero points"), nil
	}

	// The group exclusion: an operator who does not want moderators earning
	// points for moderating lists the moderator group here.
	for _, group := range groupIDs {
		for _, excluded := range rule.ExcludedGroups {
			if group == excluded {
				return ruleRefusal("the member's group is excluded from this action"), nil
			}
		}
	}

	dayStart := startOfDay(now)

	// The cooldown: the most recent settlement of this action for this
	// member. It is one indexed read on `action_type, created_at`.
	if rule.CooldownSeconds > 0 {
		last, err := e.lastSettlementAt(app, actionType, userID)
		if err != nil {
			return SettlementDecision{}, err
		}
		if !last.IsZero() && now.Sub(last) < time.Duration(rule.CooldownSeconds)*time.Second {
			return ruleRefusal("the cooldown for this action has not elapsed"), nil
		}
	}

	// The per-day COUNT limit and AMOUNT limit come from ONE aggregate, so
	// a busy member does not cost two queries per event.
	count, amount, err := e.dayUsage(app, actionType, userID, dayStart)
	if err != nil {
		return SettlementDecision{}, err
	}

	if rule.DailyLimit > 0 && count >= rule.DailyLimit {
		return ruleRefusal("the daily limit for this action has been reached"), nil
	}

	amountToMove := rule.Amount
	if rule.DailyAmountLimit > 0 {
		remaining := rule.DailyAmountLimit - amount
		if remaining <= 0 {
			return ruleRefusal("the daily point limit for this action has been reached"), nil
		}
		if amountToMove > remaining {
			// A PARTIAL settlement, not a refusal: a member who has room
			// for three points of a five-point reward gets three. Refusing
			// the whole event because of the last two points would make the
			// limit's edge behave differently from every other point of it.
			amountToMove = remaining
		}
	}

	return SettlementDecision{Allowed: true, Amount: amountToMove}, nil
}

// lastSettlementAt returns when the action last settled for a member.
//
// A member with no settlement returns the zero time, which the caller reads
// as "no cooldown applies" — a first settlement is never refused.
//
// The timestamp is read with `sql.NullString`, because `MAX(created_at)`
// over no rows is NULL and scanning NULL into a plain `string` is an ERROR
// rather than a zero value (the same trap the reader's status route fell
// into).
func (e *Engine) lastSettlementAt(app core.App, actionType, userID string) (time.Time, error) {
	accountID, err := e.userAccountID(app, userID)
	if err != nil {
		return time.Time{}, err
	}
	if accountID == "" {
		return time.Time{}, nil
	}

	var rows []struct {
		Last sql.NullString `db:"last"`
	}

	err = app.DB().
		Select("MAX(created_at) AS last").
		From(e.transactions).
		Where(dbx.And(
			dbx.HashExp{"action_type": actionType},
			dbx.Or(
				dbx.HashExp{"from_account": accountID},
				dbx.HashExp{"to_account": accountID},
			),
		)).
		All(&rows)
	if err != nil {
		return time.Time{}, errors.Wrap(err, "ledger: the last settlement could not be read")
	}

	if len(rows) == 0 || !rows[0].Last.Valid {
		return time.Time{}, nil
	}

	return parseLedgerTime(rows[0].Last.String), nil
}

// dayUsage returns how many times and for how much an action has settled
// for a member since the day started.
//
// A REVERSAL reduces the amount: a reward that was taken back was never
// earned, so a member who had a reward reversed can earn it again. It does
// not reduce the COUNT, because the settlement did happen and the count
// limit is about activity, not about value.
//
// The count and the amount are TWO queries, not one aggregate with a
// `CASE`: a `{:name}` placeholder in a `Select` fragment is not substituted
// when the query also carries a `Where`, so a combined statement binds
// nothing and answers zero — silently. The amount also has to be summed
// over the CREDIT leg alone, which the single-statement form could not
// express without the broken placeholder.
func (e *Engine) dayUsage(app core.App, actionType, userID string, dayStart time.Time) (count int, amount int64, err error) {
	accountID, err := e.userAccountID(app, userID)
	if err != nil {
		return 0, 0, err
	}
	if accountID == "" {
		return 0, 0, nil
	}

	start := dayStart.UTC().Format("2006-01-02 15:04:05.000Z")

	var countRows []struct {
		Count int `db:"count"`
	}
	err = app.DB().
		Select("COUNT(*) AS count").
		From(e.transactions).
		Where(dbx.And(
			dbx.HashExp{"action_type": actionType},
			dbx.Or(
				dbx.HashExp{"to_account": accountID},
				dbx.HashExp{"from_account": accountID},
			),
			dbx.NewExp("created_at >= {:start}", dbx.Params{"start": start}),
		)).
		All(&countRows)
	if err != nil {
		return 0, 0, errors.Wrap(err, "ledger: the day's settlement count could not be read")
	}
	if len(countRows) > 0 {
		count = countRows[0].Count
	}

	var amountRows []struct {
		Total int64 `db:"total"`
	}
	err = app.DB().
		Select("COALESCE(SUM(amount), 0) AS total").
		From(e.transactions).
		Where(dbx.And(
			dbx.HashExp{"action_type": actionType},
			dbx.HashExp{"to_account": accountID},
			dbx.NewExp("created_at >= {:start}", dbx.Params{"start": start}),
		)).
		All(&amountRows)
	if err != nil {
		return 0, 0, errors.Wrap(err, "ledger: the day's settlement amount could not be summed")
	}
	if len(amountRows) > 0 {
		amount = amountRows[0].Total
	}

	return count, amount, nil
}

// startOfDay returns the UTC midnight before a moment.
//
// The day is UTC rather than the member's local day on purpose: a per-member
// timezone would make the daily limit depend on where a member says they
// are, which is a limit a member could move. One UTC day is one day for
// everybody.
func startOfDay(now time.Time) time.Time {
	utc := now.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
}

// Settle is the event path's entry point: it asks the rule layer, and posts
// the settlement when the answer is yes.
//
// It returns the decision either way, so a caller that reports an outcome
// (a log line, an audit row) can say WHY nothing moved.
//
// The idempotency key is derived from the event, so the SAME event settling
// twice is one settlement: a post that fires the bus twice, a retried
// request, or a plugin that dispatches the event again cannot earn twice.
func (e *Engine) Settle(ctx context.Context, app core.App, actionType, userID, eventID, businessTargetID string, groupIDs []string, now time.Time) (SettlementDecision, PostResult, error) {
	decision, err := e.Decide(app, actionType, userID, groupIDs, now)
	if err != nil {
		return SettlementDecision{}, PostResult{}, err
	}
	if !decision.Allowed {
		return decision, PostResult{}, nil
	}

	// A DEDUCTION moves value OUT of the member and into the penalty
	// account; a REWARD moves it from the pool into the member. The rule's
	// amount is positive in both cases, so the direction is decided here by
	// the action's kind — never by a sign an operator could mistype.
	deduction := isDeduction(actionType)

	from, to, err := e.legsFor(app, userID, deduction)
	if err != nil {
		return SettlementDecision{}, PostResult{}, err
	}

	result, err := e.Post(ctx, app, PostRequest{
		IdempotencyKey:   "settle:" + actionType + ":" + eventID,
		EventID:          eventID,
		From:             from,
		To:               to,
		Amount:           decision.Amount,
		ActionType:       actionType,
		BusinessTargetID: businessTargetID,
		OperatorType:     OperatorSystem,
		Remark:           "automatic settlement: " + actionType,
	})
	if err != nil {
		// A deduction the member cannot cover is a REFUSAL, not a failure:
		// "you do not have the points to be fined" is an ordinary outcome
		// of a penalty rule, and the forum must not answer 500 for it.
		if deduction && errors.Is(err, ErrInsufficientFunds) {
			return ruleRefusal("the member does not hold enough points for this deduction"), PostResult{}, nil
		}
		return SettlementDecision{}, PostResult{}, err
	}

	return decision, result, nil
}

// deductionActions are the actions that take points AWAY from a member.
//
// A deduction's destination is the penalty account; a reward's source is the
// reward pool. The set is explicit rather than a prefix test, because a
// prefix test would silently classify a future action.
var deductionActions = map[string]bool{
	ActionPostDeleted:   true,
	ActionViolation:     true,
	ActionReportInvalid: true,
}

// isDeduction reports whether an action takes points from a member.
func isDeduction(actionType string) bool { return deductionActions[actionType] }

// legsFor resolves the two accounts a settlement moves between.
func (e *Engine) legsFor(app core.App, userID string, deduction bool) (from, to string, err error) {
	userAccount, err := ensureUserAccount(app, e.accounts, userID, AccountUser)
	if err != nil {
		return "", "", err
	}

	systemCode := AccountRewardPool
	if deduction {
		systemCode = AccountPenalty
	}

	systemAccount, err := ensureSystemAccount(app, e.accounts, systemCode)
	if err != nil {
		return "", "", err
	}

	if deduction {
		return userAccount.Id, systemAccount.Id, nil
	}

	return systemAccount.Id, userAccount.Id, nil
}

// SaveRule creates or updates a rule.
//
// The write is audited by the caller (the handler), which knows the
// operator and the reason. The rule layer only guarantees that the row is
// coherent: an action type the ledger does not settle is refused, because a
// rule naming an action nothing dispatches is a control that changes
// nothing.
func (e *Engine) SaveRule(app core.App, rule Rule) (Rule, error) {
	if !isKnownAction(rule.ActionType) {
		return Rule{}, errors.Wrapf(ErrUnknownAction, "%q", rule.ActionType)
	}
	if rule.Amount < 0 {
		return Rule{}, errors.New("ledger: a rule's amount cannot be negative; the direction is decided by the action")
	}

	collection, err := app.FindCollectionByNameOrId(e.rules)
	if err != nil {
		return Rule{}, errors.Wrapf(err, "ledger: the %q collection is missing", e.rules)
	}

	record, err := app.FindFirstRecordByFilter(collection, "action_type = {:action}",
		map[string]any{"action": rule.ActionType})
	if err != nil || record == nil {
		record = core.NewRecord(collection)
	}

	record.Set("action_type", rule.ActionType)
	record.Set("enabled", rule.Enabled)
	record.Set("amount", rule.Amount)
	record.Set("daily_limit", rule.DailyLimit)
	record.Set("cooldown_seconds", rule.CooldownSeconds)
	record.Set("daily_amount_limit", rule.DailyAmountLimit)
	record.Set("excluded_groups", rule.ExcludedGroups)
	record.Set("remark", rule.Remark)

	if err := app.Save(record); err != nil {
		return Rule{}, errors.Wrapf(err, "ledger: the %q rule could not be saved", rule.ActionType)
	}

	return ruleFromRecord(record), nil
}

// ListRules returns every configured rule, in a stable order.
//
// The order is the action's declaration order rather than the database's,
// so an admin page renders the same list every time and a diff of two
// listings means something.
func (e *Engine) ListRules(app core.App) ([]Rule, error) {
	collection, err := app.FindCollectionByNameOrId(e.rules)
	if err != nil {
		return nil, errors.Wrapf(err, "ledger: the %q collection is missing", e.rules)
	}

	records, err := app.FindRecordsByFilter(collection, "", "action_type", 0, 0)
	if err != nil {
		return nil, errors.Wrap(err, "ledger: the rules could not be read")
	}

	byAction := make(map[string]Rule, len(records))
	for _, record := range records {
		rule := ruleFromRecord(record)
		byAction[rule.ActionType] = rule
	}

	ordered := make([]Rule, 0, len(records))
	for _, action := range actionOrder {
		if rule, ok := byAction[action]; ok {
			ordered = append(ordered, rule)
			delete(byAction, action)
		}
	}

	// A rule naming an action the declaration order does not know still
	// appears, so nothing an operator saved is invisible.
	for _, action := range sortedActionNames(byAction) {
		ordered = append(ordered, byAction[action])
	}

	return ordered, nil
}

// actionOrder is the declaration order of the actions, which is the order
// an admin page renders them in.
var actionOrder = []string{
	ActionRegister, ActionDailySignIn, ActionCreateDiscussion, ActionCreatePost,
	ActionPostLiked, ActionPostFeatured, ActionPostPinned, ActionPostDeleted,
	ActionViolation, ActionReportValid, ActionReportInvalid,
}

// sortedActionNames returns a map's keys in a stable order.
func sortedActionNames(rules map[string]Rule) []string {
	names := make([]string, 0, len(rules))
	for name := range rules {
		names = append(names, name)
	}

	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}

	return names
}

// DeleteRule removes a rule.
//
// The rule row is not the ledger, so removing one does not touch history:
// the transactions it produced stay, and the action simply stops settling.
func (e *Engine) DeleteRule(app core.App, actionType string) error {
	collection, err := app.FindCollectionByNameOrId(e.rules)
	if err != nil {
		return errors.Wrapf(err, "ledger: the %q collection is missing", e.rules)
	}

	record, err := app.FindFirstRecordByFilter(collection, "action_type = {:action}",
		map[string]any{"action": actionType})
	if err != nil || record == nil {
		return errors.Wrapf(ErrAccountNotFound, "rule %q", actionType)
	}

	if err := app.Delete(record); err != nil {
		return errors.Wrapf(err, "ledger: the %q rule could not be removed", actionType)
	}

	return nil
}

// normaliseAction trims an action type from a request.
func normaliseAction(raw string) string { return strings.TrimSpace(raw) }
