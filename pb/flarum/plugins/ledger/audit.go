package ledger

import (
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// The audit trail.
//
// Every administrator action that changes the economy writes a row here:
// a manual adjustment, a batch operation, a forced freeze, a rule edit, a
// level change, a reconciliation that found a discrepancy.
//
// The `remark` is REQUIRED and the engine refuses an audit row without one,
// because an adjustment nobody can explain is precisely what this table
// exists to make impossible.

// The audit actions.
const (
	// AuditAdjust is one member's manual adjustment.
	AuditAdjust = "adjust"
	// AuditBatchAdjust is a batch adjustment over several members.
	AuditBatchAdjust = "batch_adjust"
	// AuditFreeze is a forced freeze.
	AuditFreeze = "freeze"
	// AuditUnfreeze is a forced release.
	AuditUnfreeze = "unfreeze"
	// AuditRuleCreate, AuditRuleUpdate and AuditRuleDelete are the rule
	// edits.
	AuditRuleCreate = "rule_create"
	AuditRuleUpdate = "rule_update"
	AuditRuleDelete = "rule_delete"
	// AuditReconcile is a reconciliation run that found a discrepancy.
	AuditReconcile = "reconcile"
	// AuditLevelChange records a level threshold or definition change.
	AuditLevelChange = "level_change"
)

// AuditEntry is one audit row.
type AuditEntry struct {
	// ID is the row's id.
	ID string
	// Action is what was done — one of the Audit* constants.
	Action string
	// OperatorID and OperatorName identify WHO did it.
	OperatorID   string
	OperatorName string
	// TargetID and TargetType identify what was acted on.
	TargetID   string
	TargetType string
	// Remark is the REQUIRED reason.
	Remark string
	// Detail carries the change itself, as a decoded JSON document.
	Detail map[string]any
	// TransactionIDs are the ledger rows the operation produced.
	TransactionIDs []string
	// CreatedAt is when it happened.
	CreatedAt time.Time
}

// AuditRequest is one audit write.
type AuditRequest struct {
	// Action is what was done.
	Action string
	// OperatorID is the account that did it. It may name a `_superusers`
	// record, which is why the column is text.
	OperatorID string
	// OperatorName is the account's display name, recorded so the trail
	// stays readable after an account is renamed or deleted.
	OperatorName string
	// TargetID and TargetType identify what was acted on.
	TargetID   string
	TargetType string
	// Remark is the reason. It is REQUIRED.
	Remark string
	// Detail and TransactionIDs are optional.
	Detail         map[string]any
	TransactionIDs []string
}

// ErrRemarkRequired reports an audited operation with no stated reason.
var ErrRemarkRequired = errors.New("ledger: an audited operation must record a reason")

// Audit writes one audit row.
//
// It refuses a row with no remark: the requirement is enforced HERE rather
// than at each handler, because a handler that forgets to check would
// produce an adjustment with no explanation and nothing would report it.
func (e *Engine) Audit(app core.App, req AuditRequest) (AuditEntry, error) {
	if req.Remark == "" {
		return AuditEntry{}, ErrRemarkRequired
	}
	if req.Action == "" {
		return AuditEntry{}, errors.New("ledger: an audit row must name its action")
	}
	if req.OperatorID == "" {
		return AuditEntry{}, errors.New("ledger: an audit row must name its operator")
	}

	collection, err := app.FindCollectionByNameOrId(e.audit)
	if err != nil {
		return AuditEntry{}, errors.Wrapf(err, "ledger: the %q collection is missing", e.audit)
	}

	record := core.NewRecord(collection)
	record.Set("action", req.Action)
	record.Set("operator_id", req.OperatorID)
	record.Set("operator_name", req.OperatorName)
	record.Set("target_id", req.TargetID)
	record.Set("target_type", req.TargetType)
	record.Set("remark", req.Remark)
	record.Set("detail", req.Detail)
	record.Set("transaction_ids", req.TransactionIDs)

	if err := app.Save(record); err != nil {
		return AuditEntry{}, errors.Wrap(err, "ledger: the audit row could not be written")
	}

	return auditFromRecord(record), nil
}

// auditFromRecord projects an audit row.
func auditFromRecord(record *core.Record) AuditEntry {
	entry := AuditEntry{
		ID:             record.Id,
		Action:         record.GetString("action"),
		OperatorID:     record.GetString("operator_id"),
		OperatorName:   record.GetString("operator_name"),
		TargetID:       record.GetString("target_id"),
		TargetType:     record.GetString("target_type"),
		Remark:         record.GetString("remark"),
		Detail:         decodeJSONObject(record.Get("detail")),
		TransactionIDs: decodeJSONStrings(record.Get("transaction_ids")),
		CreatedAt:      record.GetDateTime("created_at").Time(),
	}

	return entry
}

// ListAudit returns one page of the audit trail, newest first.
//
// It is ADMIN-ONLY at the route, because the rows name the members an
// administrator adjusted and the reasons given.
func (e *Engine) ListAudit(app core.App, action, targetID string, limit, offset int) ([]AuditEntry, int, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	collection, err := app.FindCollectionByNameOrId(e.audit)
	if err != nil {
		return nil, 0, errors.Wrapf(err, "ledger: the %q collection is missing", e.audit)
	}

	filter := ""
	params := map[string]any{}
	if action != "" {
		filter = "action = {:action}"
		params["action"] = action
	}
	if targetID != "" {
		if filter != "" {
			filter += " && "
		}
		filter += "target_id = {:target}"
		params["target"] = targetID
	}

	records, err := app.FindRecordsByFilter(collection, filter, "-created_at", limit, offset, params)
	if err != nil {
		return nil, 0, errors.Wrap(err, "ledger: the audit trail could not be read")
	}

	entries := make([]AuditEntry, 0, len(records))
	for _, record := range records {
		entries = append(entries, auditFromRecord(record))
	}

	conditions := []dbx.Expression{}
	if action != "" {
		conditions = append(conditions, dbx.HashExp{"action": action})
	}
	if targetID != "" {
		conditions = append(conditions, dbx.HashExp{"target_id": targetID})
	}

	total, err := app.CountRecords(collection, dbx.And(conditions...))
	if err != nil {
		return nil, 0, errors.Wrap(err, "ledger: the audit trail could not be counted")
	}

	return entries, int(total), nil
}
