package ledger

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// The REST API.
//
// The routes are mounted beneath the forum's base path, so every URL is
// `<basePath>/api/ledger/...`. The shapes are JSON:API's, which is what the
// forum's own frontend speaks.
//
// **THE COMPLIANCE BOUNDARY IS VISIBLE IN THE ROUTE LIST.** There is no
// transfer route, no recharge route, no withdrawal route and no exchange
// route — and no setting that would add one. The absence is the feature.

// The route paths, relative to the module base path.
const (
	pathBalance      = "/api/ledger/balance"
	pathHistory      = "/api/ledger/history"
	pathFreezes      = "/api/ledger/freezes"
	pathLevel        = "/api/ledger/level"
	pathEntitlements = "/api/ledger/entitlements"
	pathPrivileges   = "/api/ledger/privileges"
	pathRedeem       = "/api/ledger/redeem"

	// THE REST-SHAPED ALIASES THE STORE'S find() BUILDS.
	//
	// `app.store.find('ledger-entries')` derives its URL from the TYPE
	// (`apiUrl + '/' + type`), so the store asks for `/api/ledger-entries`
	// — not the `/api/ledger/history` spelling a human would write. A
	// type with no route at its own path is a request that falls through to
	// the forum's JSON:API catch-all, which the store reports as "not
	// found" and the page renders empty.
	//
	// So each PAGED type is served at its own path as well, by the SAME
	// handler: the query parameters (`page[limit]`, `page[offset]`,
	// `filter[action]`, `filter[status]`) are read from the request, so an
	// alias adds no logic. This is the arrangement the gamification port
	// uses for `leaderboard-entries`.
	pathLedgerEntries    = "/api/ledger-entries"
	pathLedgerFreezes    = "/api/ledger-freezes"
	pathLedgerPrivileges = "/api/ledger-privileges"

	pathAdminAdjust    = "/api/ledger/admin/adjust"
	pathAdminBatch     = "/api/ledger/admin/batch"
	pathAdminFreeze    = "/api/ledger/admin/freeze"
	pathAdminUnfreeze  = "/api/ledger/admin/unfreeze"
	pathAdminRules     = "/api/ledger/admin/rules"
	pathAdminRule      = "/api/ledger/admin/rules/{action}"
	pathAdminLevels    = "/api/ledger/admin/levels"
	pathAdminLevel     = "/api/ledger/admin/levels/{level}"
	pathAdminReconcile = "/api/ledger/admin/reconcile"
	pathAdminAudit     = "/api/ledger/admin/audit"
	pathAdminSummary   = "/api/ledger/admin/summary"
	pathAdminReverse   = "/api/ledger/admin/transactions/{id}/reverse"
	pathAdminEntitle   = "/api/ledger/admin/entitlements"
	pathAdminAward     = "/api/ledger/admin/award"
)

// declareRoutes declares the plugin's routes.
//
// **EVERY WRITE ROUTE IS REGISTERED FOR ITS OWN VERB AND FOR POST.** The
// reused Flarum frontend rewrites every method other than GET and POST into
// a POST carrying `X-HTTP-Method-Override`, and PocketBase bakes the method
// into the route pattern — so a PATCH-only or DELETE-only route is
// UNREACHABLE from the SPA. The POST twin resolves the effective method
// itself and refuses a plain POST with a 405 (the same trap the like toggle,
// the poll vote route and the sitemap rebuild each paid for).
func (p *Plugin) declareRoutes(ext *plugin.Extenders) {
	// --- the member's own surface --------------------------------------
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathBalance, Handler: p.balanceHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathHistory, Handler: p.historyHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathFreezes, Handler: p.freezesHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathLevel, Handler: p.levelHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathEntitlements, Handler: p.entitlementsHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathPrivileges, Handler: p.privilegesHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathRedeem, Handler: p.redeemHandler})

	// The store's own spellings of the three paged types.
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathLedgerEntries, Handler: p.historyHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathLedgerFreezes, Handler: p.freezesHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathLedgerPrivileges, Handler: p.privilegesHandler})

	// --- the administrator's surface -----------------------------------
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminAdjust, Handler: p.adminAdjustHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminBatch, Handler: p.adminBatchHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminFreeze, Handler: p.adminFreezeHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminUnfreeze, Handler: p.adminUnfreezeHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminReverse, Handler: p.adminReverseHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminAward, Handler: p.adminAwardHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminReconcile, Handler: p.adminReconcileHandler})

	// A path may be registered ONCE per method. `POST /rules/{action}` is
	// the twin of BOTH the PATCH (a save) and the DELETE (a removal), and
	// registering it twice makes `http.ServeMux` PANIC at mount time — the
	// pattern conflicts with itself and the process never listens. So one
	// POST handler dispatches on the effective method, which is also what
	// `X-HTTP-Method-Override` exists for.
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathAdminRules, Handler: p.adminRulesHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminRules, Handler: p.adminRuleSaveHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPatch, Path: pathAdminRule, Handler: p.adminRuleSaveHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodDelete, Path: pathAdminRule, Handler: p.adminRuleDeleteHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminRule, Handler: p.adminRuleDispatchHandler})

	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathAdminLevels, Handler: p.adminLevelsHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminLevels, Handler: p.adminLevelSaveHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPatch, Path: pathAdminLevel, Handler: p.adminLevelSaveHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodDelete, Path: pathAdminLevel, Handler: p.adminLevelDeleteHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodPost, Path: pathAdminLevel, Handler: p.adminLevelDispatchHandler})

	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathAdminAudit, Handler: p.adminAuditHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathAdminSummary, Handler: p.adminSummaryHandler})
	ext.AddRoute(plugin.RouteDef{Method: http.MethodGet, Path: pathAdminEntitle, Handler: p.adminEntitlementsHandler})
}

// --- the member's surface ------------------------------------------------

// balanceHandler serves GET /api/ledger/balance.
//
// It answers the member's own balance, frozen amount and lifetime totals.
// The numbers come from the LEDGER, so the surface a member checks is the
// surface the reconciliation verifies.
func (p *Plugin) balanceHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to see your points.")
	}

	summary, err := p.engine.Summary(e.App, actor.ID())
	if err != nil {
		return p.fail(e, "Your balance could not be read.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerBalance,
			"id":   actor.ID(),
			"attributes": map[string]any{
				"balance":   summary.Balance,
				"frozen":    summary.Frozen,
				"available": summary.Available,
				"totalIn":   summary.TotalIn,
				"totalOut":  summary.TotalOut,
			},
		},
	})
}

// historyHandler serves GET /api/ledger/history.
//
// It pages the member's own history, newest first. The pagination metadata
// is the four fields the frontend reads — `meta.page.total`,
// `meta.page.offset`, `meta.perPage` and `links.next`, the last of which IS
// the "load more" control.
func (p *Plugin) historyHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to see your history.")
	}

	limit, offset := pageWindow(e)
	action := normaliseAction(e.Request.URL.Query().Get("filter[action]"))

	accountID, err := p.engine.userAccountID(e.App, actor.ID())
	if err != nil {
		return p.fail(e, "Your history could not be read.", err)
	}

	// A member with no account has no history: an empty page is the
	// truthful answer, and creating an account for a read would write on
	// every page load.
	if accountID == "" {
		meta, links := api.Paginate(e, 0, limit, offset)
		return api.WriteDocument(e, http.StatusOK, api.Document{
			Data:  []any{},
			Meta:  meta,
			Links: links,
		})
	}

	entries, total, err := p.engine.ListEntries(e.App, accountID, action, limit, offset)
	if err != nil {
		return p.fail(e, "Your history could not be read.", err)
	}

	data := make([]any, 0, len(entries))
	for _, entry := range entries {
		data = append(data, entryResource(entry))
	}

	meta, links := api.Paginate(e, total, limit, offset)

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data, Meta: meta, Links: links})
}

// entryResource renders one ledger row.
//
// The member's own history carries the COUNTERPARTY as an account id, not
// as a resolved account: the counterparty of a reward is the forum's reward
// pool, and naming the forum's internal accounts to a member would expose
// the economy's structure for no benefit. The direction (`credit`/`debit`)
// and the action are what a member needs.
func entryResource(entry Entry) map[string]any {
	return map[string]any{
		"type": TypeLedgerEntry,
		"id":   entry.ID,
		"attributes": map[string]any{
			"amount":           entry.Amount,
			"actionType":       entry.ActionType,
			"direction":        entry.Direction,
			"status":           entry.Status,
			"remark":           entry.Remark,
			"businessTargetId": entry.BusinessTargetID,
			"operatorType":     entry.OperatorType,
			"createdAt":        entry.CreatedAt,
			"reverses":         entry.Reverses,
		},
	}
}

// freezesHandler serves GET /api/ledger/freezes.
func (p *Plugin) freezesHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to see your frozen points.")
	}

	limit, offset := pageWindow(e)
	status := strings.TrimSpace(e.Request.URL.Query().Get("filter[status]"))

	freezes, total, err := p.engine.ListFreezes(e.App, actor.ID(), status, limit, offset)
	if err != nil {
		return p.fail(e, "Your frozen points could not be read.", err)
	}

	data := make([]any, 0, len(freezes))
	for _, freeze := range freezes {
		data = append(data, freezeResource(freeze))
	}

	meta, links := api.Paginate(e, total, limit, offset)

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data, Meta: meta, Links: links})
}

// freezeResource renders one hold.
func freezeResource(freeze FreezeRecord) map[string]any {
	return map[string]any{
		"type": TypeLedgerFreeze,
		"id":   freeze.ID,
		"attributes": map[string]any{
			"freezeSn":      freeze.FreezeSN,
			"amount":        freeze.Amount,
			"status":        freeze.Status,
			"privilege":     freeze.Privilege,
			"businessOrder": freeze.BusinessOrder,
			"expiresAt":     freeze.ExpiresAt,
			"remark":        freeze.Remark,
			"createdAt":     freeze.CreatedAt,
		},
	}
}

// levelHandler serves GET /api/ledger/level.
func (p *Plugin) levelHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to see your level.")
	}

	progress, summary, err := p.engine.MemberLevel(e.App, actor.ID())
	if err != nil {
		return p.fail(e, "Your level could not be read.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerLevel,
			"id":   actor.ID(),
			"attributes": map[string]any{
				"level":      progress.Current.Number,
				"name":       progress.Current.Name,
				"color":      progress.Current.Color,
				"icon":       progress.Current.Icon,
				"points":     progress.Points,
				"toNext":     progress.ToNext,
				"progress":   progress.Progress,
				"nextLevel":  nextLevelNumber(progress),
				"privileges": progress.Current.Privileges,
				"balance":    summary.Balance,
			},
		},
	})
}

// nextLevelNumber returns the next level's number, or 0 at the top.
func nextLevelNumber(progress LevelProgress) int {
	if progress.Next == nil {
		return 0
	}

	return progress.Next.Number
}

// entitlementsHandler serves GET /api/ledger/entitlements.
func (p *Plugin) entitlementsHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to see your privileges.")
	}

	entitlements, err := p.engine.ActiveEntitlements(e.App, actor.ID(), p.now())
	if err != nil {
		return p.fail(e, "Your privileges could not be read.", err)
	}

	data := make([]any, 0, len(entitlements))
	for _, entitlement := range entitlements {
		data = append(data, entitlementResource(entitlement))
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data})
}

// entitlementResource renders one granted privilege.
func entitlementResource(entitlement Entitlement) map[string]any {
	return map[string]any{
		"type": TypeLedgerEntitlement,
		"id":   entitlement.ID,
		"attributes": map[string]any{
			"privilege": entitlement.Privilege,
			"value":     entitlement.Value,
			"expiresAt": entitlement.ExpiresAt,
			"freezeSn":  entitlement.FreezeSN,
		},
	}
}

// privilegesHandler serves GET /api/ledger/privileges.
//
// It answers what a member may buy and for how much, so a redemption page
// can render the shop without hardcoding prices that an operator has since
// changed.
func (p *Plugin) privilegesHandler(e *core.RequestEvent) error {
	costs, err := PrivilegeCosts(e.App)
	if err != nil {
		return p.fail(e, "The privilege catalogue could not be read.", err)
	}

	data := make([]any, 0, len(costs))
	for _, cost := range costs {
		data = append(data, map[string]any{
			"type": TypeLedgerPrivilege,
			"id":   cost.Privilege,
			"attributes": map[string]any{
				"privilege": cost.Privilege,
				"cost":      cost.Amount,
				"days":      cost.Days,
				"enabled":   cost.Enabled,
			},
		})
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data})
}

// redeemHandler serves POST /api/ledger/redeem.
//
// The body is the JSON:API envelope (`data.attributes`) or the flat form,
// because the forum's own frontend posts one and an API consumer the other.
func (p *Plugin) redeemHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to redeem points.")
	}
	if err := api.VerifyCSRF(e); err != nil {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "The request could not be verified.")
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	privilege := stringOf(attributes["privilege"])
	value := stringOf(attributes["value"])
	key := stringOf(attributes["idempotencyKey"])

	if privilege == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A privilege is required.")
	}
	if key == "" {
		// The key is required rather than generated: a generated key would
		// make a retried request a SECOND redemption, and the client is the
		// only party that knows whether two clicks are one intention.
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"An idempotency key is required so a retried redemption is not charged twice.")
	}

	result, err := p.engine.Redeem(e.Request.Context(), e.App, RedeemRequest{
		UserID:         actor.ID(),
		Privilege:      privilege,
		Value:          value,
		IdempotencyKey: key,
		OperatorType:   OperatorUser,
		OperatorID:     actor.ID(),
		Now:            p.now(),
	})
	if err != nil {
		return p.failRedemption(e, err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerRedemption,
			"id":   result.Freeze.FreezeSN,
			"attributes": map[string]any{
				"freezeSn":      result.Freeze.FreezeSN,
				"amount":        result.Freeze.Amount,
				"status":        result.Freeze.Status,
				"privilege":     result.Freeze.Privilege,
				"entitlementId": result.EntitlementID,
				"transactionId": result.TransactionID,
				"duplicate":     result.Duplicate,
			},
		},
	})
}

// failRedemption renders a redemption failure with the right status.
//
// A member who cannot afford a privilege is a 422 with a message that says
// so — not a 500, and not a generic failure that leaves them guessing.
func (p *Plugin) failRedemption(e *core.RequestEvent, err error) error {
	switch {
	case errorsIs(err, ErrInsufficientFunds):
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"You do not have enough points for that.")
	case errorsIs(err, ErrAmountNotPositive), errorsIs(err, ErrAmountTooLarge):
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"That privilege's price is not a valid amount.")
	default:
		return p.fail(e, "The redemption could not be completed.", err)
	}
}

// --- the administrator's surface ----------------------------------------

// adminAdjustHandler serves POST /api/ledger/admin/adjust.
func (p *Plugin) adminAdjustHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	userID := stringOf(attributes["userId"])
	remark := stringOf(attributes["remark"])
	key := stringOf(attributes["idempotencyKey"])
	amount := int64Of(attributes["amount"])
	deduct := boolOf(attributes["deduct"])

	if userID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A member is required.")
	}
	if amount <= 0 {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"The amount must be a positive whole number of points; use `deduct` to take points away.")
	}
	if strings.TrimSpace(remark) == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"A reason is required for every adjustment.")
	}
	if key == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "An idempotency key is required.")
	}

	result, err := p.engine.Adjust(e.Request.Context(), e.App, AdjustRequest{
		UserID:         userID,
		Amount:         amount,
		Deduct:         deduct,
		Remark:         remark,
		OperatorID:     actor.ID(),
		OperatorName:   operatorName(actor),
		IdempotencyKey: key,
		Now:            p.now(),
	})
	if err != nil {
		if errorsIs(err, ErrInsufficientFunds) {
			return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
				"That member does not hold enough points for this deduction.")
		}
		if errorsIs(err, ErrRemarkRequired) {
			return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
				"A reason is required for every adjustment.")
		}
		return p.fail(e, "The adjustment could not be applied.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerAdjustment,
			"id":   result.TransactionID,
			"attributes": map[string]any{
				"transactionId": result.TransactionID,
				"balance":       result.Balance,
				"duplicate":     result.Duplicate,
				"auditId":       result.AuditID,
			},
		},
	})
}

// adminBatchHandler serves POST /api/ledger/admin/batch.
func (p *Plugin) adminBatchHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	userIDs := stringsOf(attributes["userIds"])
	remark := stringOf(attributes["remark"])
	key := stringOf(attributes["idempotencyKey"])
	amount := int64Of(attributes["amount"])
	deduct := boolOf(attributes["deduct"])

	if len(userIDs) == 0 {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "At least one member is required.")
	}
	if amount <= 0 {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The amount must be positive.")
	}
	if strings.TrimSpace(remark) == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A reason is required.")
	}
	if key == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "An idempotency key is required.")
	}

	result, err := p.engine.BatchAdjust(e.Request.Context(), e.App, BatchAdjustRequest{
		UserIDs:      userIDs,
		Amount:       amount,
		Deduct:       deduct,
		Remark:       remark,
		OperatorID:   actor.ID(),
		OperatorName: operatorName(actor),
		BatchKey:     key,
		Now:          p.now(),
	})
	if err != nil {
		return p.fail(e, "The batch adjustment could not be applied.", err)
	}

	failed := make([]any, 0, len(result.Failed))
	for _, failure := range result.Failed {
		failed = append(failed, map[string]any{"userId": failure.UserID, "reason": failure.Reason})
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerBatchAdjustment,
			"id":   result.AuditID,
			"attributes": map[string]any{
				"adjusted":       result.Adjusted,
				"failed":         failed,
				"auditId":        result.AuditID,
				"transactionIds": result.TransactionIDs,
			},
		},
	})
}

// adminFreezeHandler serves POST /api/ledger/admin/freeze.
func (p *Plugin) adminFreezeHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	userID := stringOf(attributes["userId"])
	remark := stringOf(attributes["remark"])
	key := stringOf(attributes["idempotencyKey"])
	amount := int64Of(attributes["amount"])
	minutes := int64Of(attributes["minutes"])

	if userID == "" || amount <= 0 || remark == "" || key == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"A member, a positive amount, a reason and an idempotency key are required.")
	}

	ttl := DefaultFreezeTTL
	if minutes > 0 {
		ttl = time.Duration(minutes) * time.Minute
	}

	freeze, auditID, err := p.engine.ForceFreeze(e.Request.Context(), e.App, ForceFreezeRequest{
		UserID:         userID,
		Amount:         amount,
		Reason:         remark,
		OperatorID:     actor.ID(),
		OperatorName:   operatorName(actor),
		IdempotencyKey: key,
		TTL:            ttl,
		Now:            p.now(),
	})
	if err != nil {
		if errorsIs(err, ErrInsufficientFunds) {
			return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
				"That member does not hold enough points to freeze that amount.")
		}
		return p.fail(e, "The freeze could not be applied.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerFreeze,
			"id":   freeze.ID,
			"attributes": map[string]any{
				"freezeSn":  freeze.FreezeSN,
				"amount":    freeze.Amount,
				"status":    freeze.Status,
				"expiresAt": freeze.ExpiresAt,
				"auditId":   auditID,
			},
		},
	})
}

// adminUnfreezeHandler serves POST /api/ledger/admin/unfreeze.
func (p *Plugin) adminUnfreezeHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	freezeSN := stringOf(attributes["freezeSn"])
	remark := stringOf(attributes["remark"])

	if freezeSN == "" || strings.TrimSpace(remark) == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"A freeze serial and a reason are required.")
	}

	freeze, auditID, err := p.engine.ForceUnfreeze(e.Request.Context(), e.App,
		freezeSN, actor.ID(), operatorName(actor), remark)
	if err != nil {
		return p.fail(e, "The freeze could not be released.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerFreeze,
			"id":   freeze.ID,
			"attributes": map[string]any{
				"freezeSn": freeze.FreezeSN,
				"amount":   freeze.Amount,
				"status":   freeze.Status,
				"auditId":  auditID,
			},
		},
	})
}

// adminReverseHandler serves POST /api/ledger/admin/transactions/{id}/reverse.
//
// A reversal is the ONLY correction the ledger allows: the original row is
// never touched, and a new row moves the value back.
func (p *Plugin) adminReverseHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	transactionID := e.Request.PathValue("id")
	if transactionID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A transaction is required.")
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	remark := stringOf(attributes["remark"])
	if strings.TrimSpace(remark) == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"A reason is required for a reversal.")
	}

	result, err := p.engine.Reverse(e.Request.Context(), e.App, transactionID, actor.ID(), OperatorAdmin, remark)
	if err != nil {
		return p.fail(e, "The transaction could not be reversed.", err)
	}

	_, auditErr := p.engine.Audit(e.App, AuditRequest{
		Action:         AuditAdjust,
		OperatorID:     actor.ID(),
		OperatorName:   operatorName(actor),
		TargetID:       transactionID,
		TargetType:     "ledger_transaction",
		Remark:         remark,
		TransactionIDs: []string{result.TransactionID},
		Detail: map[string]any{
			"reverses":  transactionID,
			"reversal":  result.TransactionID,
			"duplicate": result.Duplicate,
		},
	})
	if auditErr != nil {
		p.logger.Warn("ledger: a reversal's audit row could not be written", "error", auditErr.Error())
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerReversal,
			"id":   result.TransactionID,
			"attributes": map[string]any{
				"reverses":      transactionID,
				"transactionId": result.TransactionID,
				"duplicate":     result.Duplicate,
			},
		},
	})
}

// adminAwardHandler serves POST /api/ledger/admin/award.
//
// It settles the featured or pinned reward for a post's author — an
// operator's decision the core dispatches no event for.
func (p *Plugin) adminAwardHandler(e *core.RequestEvent) error {
	// The administrator's AUTHORITY is what the gate checks; the award
	// itself is settled by the rule layer, which names the post's author
	// as the beneficiary — so the operator is not recorded on the row.
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	postID := stringOf(attributes["postId"])
	action := normaliseAction(stringOf(attributes["action"]))

	if postID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A post is required.")
	}
	if action != ActionPostFeatured && action != ActionPostPinned {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"Only a featured or pinned award can be granted by hand.")
	}

	decision, result, err := p.awardFeatured(e.Request.Context(), e.App, action, postID)
	if err != nil {
		return p.fail(e, "The award could not be settled.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerAward,
			"id":   postID,
			"attributes": map[string]any{
				"allowed":       decision.Allowed,
				"reason":        decision.Reason,
				"amount":        decision.Amount,
				"transactionId": result.TransactionID,
			},
		},
	})
}

// adminReconcileHandler serves POST /api/ledger/admin/reconcile.
//
// It is the one-click trigger the operator's runbook calls for: a full
// reconciliation on demand, with `dryRun` deciding whether the
// discrepancies are corrected or only reported.
func (p *Plugin) adminReconcileHandler(e *core.RequestEvent) error {
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	body := map[string]any{}
	_ = api.DecodeBody(e, &body)
	attributes := attributesOf(body)
	dryRun := boolOf(attributes["dryRun"])

	report, err := p.engine.ReconcileBalances(e.Request.Context(), e.App, !dryRun)
	if err != nil {
		return p.fail(e, "The reconciliation could not be run.", err)
	}

	discrepancies := make([]any, 0, len(report.Discrepancies))
	for _, discrepancy := range report.Discrepancies {
		discrepancies = append(discrepancies, map[string]any{
			"accountId": discrepancy.AccountID,
			"userId":    discrepancy.UserID,
			"kind":      discrepancy.Kind,
			"cached":    discrepancy.Cached,
			"ledger":    discrepancy.Ledger,
			"delta":     discrepancy.Delta,
		})
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerReconciliation,
			"id":   report.StartedAt.Format(time.RFC3339),
			"attributes": map[string]any{
				"checked":       report.Checked,
				"discrepancies": discrepancies,
				"corrected":     report.Corrected,
				"dryRun":        dryRun,
				"startedAt":     report.StartedAt,
				"finishedAt":    report.FinishedAt,
			},
		},
	})
}

// adminRulesHandler serves GET /api/ledger/admin/rules.
func (p *Plugin) adminRulesHandler(e *core.RequestEvent) error {
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	rules, err := p.engine.ListRules(e.App)
	if err != nil {
		return p.fail(e, "The rules could not be read.", err)
	}

	data := make([]any, 0, len(rules))
	for _, rule := range rules {
		data = append(data, ruleResource(rule))
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data})
}

// ruleResource renders one rule.
func ruleResource(rule Rule) map[string]any {
	return map[string]any{
		"type": TypeLedgerRule,
		"id":   rule.ID,
		"attributes": map[string]any{
			"actionType":       rule.ActionType,
			"enabled":          rule.Enabled,
			"amount":           rule.Amount,
			"dailyLimit":       rule.DailyLimit,
			"cooldownSeconds":  rule.CooldownSeconds,
			"dailyAmountLimit": rule.DailyAmountLimit,
			"excludedGroups":   rule.ExcludedGroups,
			"remark":           rule.Remark,
		},
	}
}

// adminRuleSaveHandler serves POST and PATCH /api/ledger/admin/rules[/{action}].
func (p *Plugin) adminRuleSaveHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	action := normaliseAction(stringOf(attributes["actionType"]))
	if action == "" {
		action = normaliseAction(e.Request.PathValue("action"))
	}
	if action == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "An action type is required.")
	}

	remark := stringOf(attributes["remark"])
	if strings.TrimSpace(remark) == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"A reason is required for every rule change.")
	}

	rule := Rule{
		ActionType:       action,
		Enabled:          boolOf(attributes["enabled"]),
		Amount:           int64Of(attributes["amount"]),
		DailyLimit:       int(int64Of(attributes["dailyLimit"])),
		CooldownSeconds:  int(int64Of(attributes["cooldownSeconds"])),
		DailyAmountLimit: int64Of(attributes["dailyAmountLimit"]),
		ExcludedGroups:   stringsOf(attributes["excludedGroups"]),
		Remark:           remark,
	}

	saved, err := p.engine.SaveRule(e.App, rule)
	if err != nil {
		return p.fail(e, "The rule could not be saved.", err)
	}

	_, auditErr := p.engine.Audit(e.App, AuditRequest{
		Action:       AuditRuleUpdate,
		OperatorID:   actor.ID(),
		OperatorName: operatorName(actor),
		TargetID:     action,
		TargetType:   "ledger_rule",
		Remark:       remark,
		Detail: map[string]any{
			"rule": saved,
		},
	})
	if auditErr != nil {
		p.logger.Warn("ledger: a rule change's audit row could not be written", "error", auditErr.Error())
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: ruleResource(saved)})
}

// adminRuleDispatchHandler serves the POST twin of the rule path.
//
// The same URL answers a save (PATCH) and a removal (DELETE), and the
// OVERRIDE — not the URL — tells them apart: the frontend rewrites both
// into a POST carrying `X-HTTP-Method-Override`, and PocketBase matches the
// REAL method before any handler runs. A POST that names no override is
// refused with a 405 rather than silently treated as a save.
func (p *Plugin) adminRuleDispatchHandler(e *core.RequestEvent) error {
	switch api.EffectiveMethod(e) {
	case http.MethodDelete:
		return p.adminRuleDeleteHandler(e)
	case http.MethodPatch:
		return p.adminRuleSaveHandler(e)
	default:
		return api.WriteMethodError(e, api.RequireMethod(e, http.MethodPatch))
	}
}

// adminLevelDispatchHandler serves the POST twin of the level path.
func (p *Plugin) adminLevelDispatchHandler(e *core.RequestEvent) error {
	switch api.EffectiveMethod(e) {
	case http.MethodDelete:
		return p.adminLevelDeleteHandler(e)
	case http.MethodPatch:
		return p.adminLevelSaveHandler(e)
	default:
		return api.WriteMethodError(e, api.RequireMethod(e, http.MethodPatch))
	}
}

// adminRuleDeleteHandler serves DELETE /api/ledger/admin/rules/{action} and
// its POST twin.
func (p *Plugin) adminRuleDeleteHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	if api.EffectiveMethod(e) != http.MethodDelete {
		return api.WriteMethodError(e, api.RequireMethod(e, http.MethodDelete))
	}

	action := normaliseAction(e.Request.PathValue("action"))
	if action == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "An action type is required.")
	}

	body := map[string]any{}
	_ = api.DecodeBody(e, &body)
	remark := stringOf(attributesOf(body)["remark"])
	if strings.TrimSpace(remark) == "" {
		remark = "the rule was removed"
	}

	if err := p.engine.DeleteRule(e.App, action); err != nil {
		return p.fail(e, "The rule could not be removed.", err)
	}

	_, auditErr := p.engine.Audit(e.App, AuditRequest{
		Action:       AuditRuleDelete,
		OperatorID:   actor.ID(),
		OperatorName: operatorName(actor),
		TargetID:     action,
		TargetType:   "ledger_rule",
		Remark:       remark,
	})
	if auditErr != nil {
		p.logger.Warn("ledger: a rule removal's audit row could not be written", "error", auditErr.Error())
	}

	return api.WriteDocument(e, http.StatusNoContent, api.Document{Data: nil})
}

// adminLevelsHandler serves GET /api/ledger/admin/levels.
func (p *Plugin) adminLevelsHandler(e *core.RequestEvent) error {
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	levels, err := p.engine.ListLevels(e.App)
	if err != nil {
		return p.fail(e, "The levels could not be read.", err)
	}

	data := make([]any, 0, len(levels))
	for _, level := range levels {
		data = append(data, levelResource(level))
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data})
}

// levelResource renders one level.
func levelResource(level Level) map[string]any {
	return map[string]any{
		"type": TypeLedgerLevelDefinition,
		"id":   level.ID,
		"attributes": map[string]any{
			"level":      level.Number,
			"name":       level.Name,
			"threshold":  level.Threshold,
			"privileges": level.Privileges,
			"groupId":    level.GroupID,
			"color":      level.Color,
			"icon":       level.Icon,
		},
	}
}

// adminLevelSaveHandler serves POST and PATCH /api/ledger/admin/levels[/{level}].
func (p *Plugin) adminLevelSaveHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The request could not be read.")
	}
	attributes := attributesOf(body)

	number := int(int64Of(attributes["level"]))
	if number == 0 {
		if raw := e.Request.PathValue("level"); raw != "" {
			parsed, parseErr := strconv.Atoi(raw)
			if parseErr == nil {
				number = parsed
			}
		}
	}

	remark := stringOf(attributes["remark"])
	if strings.TrimSpace(remark) == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed,
			"A reason is required for every level change.")
	}

	saved, err := p.engine.SaveLevel(e.App, Level{
		Number:     number,
		Name:       stringOf(attributes["name"]),
		Threshold:  int64Of(attributes["threshold"]),
		Privileges: stringsOf(attributes["privileges"]),
		GroupID:    stringOf(attributes["groupId"]),
		Color:      stringOf(attributes["color"]),
		Icon:       stringOf(attributes["icon"]),
	})
	if err != nil {
		return p.fail(e, "The level could not be saved.", err)
	}

	_, auditErr := p.engine.Audit(e.App, AuditRequest{
		Action:       AuditLevelChange,
		OperatorID:   actor.ID(),
		OperatorName: operatorName(actor),
		TargetID:     strconv.Itoa(saved.Number),
		TargetType:   "ledger_level",
		Remark:       remark,
		Detail:       map[string]any{"level": saved},
	})
	if auditErr != nil {
		p.logger.Warn("ledger: a level change's audit row could not be written", "error", auditErr.Error())
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: levelResource(saved)})
}

// adminLevelDeleteHandler serves DELETE /api/ledger/admin/levels/{level}.
func (p *Plugin) adminLevelDeleteHandler(e *core.RequestEvent) error {
	actor, ok, err := requireAdmin(e)
	if err != nil || !ok {
		return err
	}

	if api.EffectiveMethod(e) != http.MethodDelete {
		return api.WriteMethodError(e, api.RequireMethod(e, http.MethodDelete))
	}

	number, parseErr := strconv.Atoi(e.Request.PathValue("level"))
	if parseErr != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A level number is required.")
	}

	if err := p.engine.DeleteLevel(e.App, number); err != nil {
		return p.fail(e, "The level could not be removed.", err)
	}

	_, auditErr := p.engine.Audit(e.App, AuditRequest{
		Action:       AuditLevelChange,
		OperatorID:   actor.ID(),
		OperatorName: operatorName(actor),
		TargetID:     strconv.Itoa(number),
		TargetType:   "ledger_level",
		Remark:       "the level was removed",
	})
	if auditErr != nil {
		p.logger.Warn("ledger: a level removal's audit row could not be written", "error", auditErr.Error())
	}

	return api.WriteDocument(e, http.StatusNoContent, api.Document{Data: nil})
}

// adminAuditHandler serves GET /api/ledger/admin/audit.
func (p *Plugin) adminAuditHandler(e *core.RequestEvent) error {
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	limit, offset := pageWindow(e)
	query := e.Request.URL.Query()
	action := strings.TrimSpace(query.Get("filter[action]"))
	targetID := strings.TrimSpace(query.Get("filter[target]"))

	entries, total, err := p.engine.ListAudit(e.App, action, targetID, limit, offset)
	if err != nil {
		return p.fail(e, "The audit trail could not be read.", err)
	}

	data := make([]any, 0, len(entries))
	for _, entry := range entries {
		data = append(data, map[string]any{
			"type": TypeLedgerAuditLog,
			"id":   entry.ID,
			"attributes": map[string]any{
				"action":         entry.Action,
				"operatorId":     entry.OperatorID,
				"operatorName":   entry.OperatorName,
				"targetId":       entry.TargetID,
				"targetType":     entry.TargetType,
				"remark":         entry.Remark,
				"detail":         entry.Detail,
				"transactionIds": entry.TransactionIDs,
				"createdAt":      entry.CreatedAt,
			},
		})
	}

	meta, links := api.Paginate(e, total, limit, offset)

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data, Meta: meta, Links: links})
}

// adminSummaryHandler serves GET /api/ledger/admin/summary.
//
// It answers the instance-wide numbers an operator watches: the total
// supply, the account and transaction counts, and the members holding
// points.
func (p *Plugin) adminSummaryHandler(e *core.RequestEvent) error {
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	total, err := p.engine.platformTotal(e.App)
	if err != nil {
		return p.fail(e, "The ledger summary could not be read.", err)
	}

	frozen, err := p.frozenTotal(e.App)
	if err != nil {
		return p.fail(e, "The ledger summary could not be read.", err)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": TypeLedgerSummary,
			"id":   "instance",
			"attributes": map[string]any{
				"totalSupply":  total.Sum,
				"accounts":     total.Accounts,
				"transactions": total.Transactions,
				"frozenTotal":  frozen,
			},
		},
	})
}

// adminEntitlementsHandler serves GET /api/ledger/admin/entitlements.
func (p *Plugin) adminEntitlementsHandler(e *core.RequestEvent) error {
	if _, ok, err := requireAdmin(e); err != nil || !ok {
		return err
	}

	userID := strings.TrimSpace(e.Request.URL.Query().Get("filter[user]"))
	if userID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A member is required.")
	}

	entitlements, err := p.engine.ActiveEntitlements(e.App, userID, p.now())
	if err != nil {
		return p.fail(e, "The entitlements could not be read.", err)
	}

	data := make([]any, 0, len(entitlements))
	for _, entitlement := range entitlements {
		data = append(data, entitlementResource(entitlement))
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: data})
}

// --- the shared helpers --------------------------------------------------

// requireAdmin resolves the caller and insists they administer the forum.
//
// It answers 403 rather than 404: the endpoint's existence is not the
// secret, the numbers are — which is the statistics plugin's rule too.
func requireAdmin(e *core.RequestEvent) (adminActor, bool, error) {
	actor, err := api.CurrentActor(e)
	if err != nil || !actor.IsAuthenticated() {
		return adminActor{}, false, api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated,
			"You must be signed in to do that.")
	}

	if !actor.IsAdmin() {
		return adminActor{}, false, api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied,
			"You are not allowed to administer the points ledger.")
	}

	if err := api.VerifyCSRF(e); err != nil {
		return adminActor{}, false, api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied,
			"The request could not be verified.")
	}

	return adminActor{id: actor.ID(), name: actorDisplayName(actor)}, true, nil
}

// adminActor is the resolved administrator.
type adminActor struct {
	// id is the administrator's account id.
	id string
	// name is their display name, recorded in the audit trail so it stays
	// readable after an account is renamed or deleted.
	name string
}

// ID returns the administrator's account id.
func (a adminActor) ID() string { return a.id }

// operatorName returns the administrator's display name.
func operatorName(actor adminActor) string { return actor.name }

// fail renders an internal failure and logs the underlying error.
//
// The client sees a generic message: an internal error's text can name
// tables, columns and paths, none of which belong in a response.
func (p *Plugin) fail(e *core.RequestEvent, detail string, err error) error {
	p.logger.Error("ledger: a request failed",
		"path", e.Request.URL.Path, "detail", detail, "error", err.Error())

	return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, detail)
}

// frozenTotal sums every member's escrowed value.
func (p *Plugin) frozenTotal(app core.App) (int64, error) {
	collection, err := app.FindCollectionByNameOrId(p.engine.accounts)
	if err != nil {
		return 0, err
	}

	records, err := app.FindRecordsByFilter(collection, "kind = {:kind}", "", 0, 0,
		map[string]any{"kind": AccountEscrow})
	if err != nil {
		return 0, err
	}

	var total int64
	for _, record := range records {
		balance, err := p.engine.balanceFromLedger(app, record.Id)
		if err != nil {
			return 0, err
		}
		total += balance
	}

	return total, nil
}

// pageWindow reads the page window a request asked for.
//
// The names are upstream's (`page[limit]`, `page[offset]`), and the bounds
// are the forum's own: twenty by default, a hundred at most. An unbounded
// page would let one request pull a member's whole history into memory on
// a 256 MB machine.
func pageWindow(e *core.RequestEvent) (limit, offset int) {
	query := e.Request.URL.Query()

	limit = 20
	if raw := query.Get("page[limit]"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 100 {
		limit = 100
	}

	offset = 0
	if raw := query.Get("page[offset]"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			offset = parsed
		}
	}

	return limit, offset
}
