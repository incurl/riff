package api

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/search"

	"github.com/incurl/riff/internal/guard"
)

// pbRecordsCRUDHandler returns a handler that proxies a
// (method, path) pair onto a PocketBase collection via
// the live record-fetch / save / delete APIs. The
// upstream Memos REST surface expected list/get/create/
// update/delete on every collection; the 2026-10-17
// design reuses the in-process record layer (so the
// schema rules, hooks, and rate limits all apply
// unchanged) instead of re-dispatching through PB's
// /api/collections/{name}/records routes.
//
// The path-to-collection mapping is the same one
// upstream Memos used:
//
//	GET    /memos/api/users            ->  users list
//	GET    /memos/api/users/{name}     ->  users/{name}
//	POST   /memos/api/users            ->  users create
//	PATCH  /memos/api/users/{name}     ->  users/{name} update
//	DELETE /memos/api/users/{name}     ->  users/{name} delete
//
// Auth, rule, and rate-limit policy are unchanged
// because every write path goes through
// e.App.Save(rec), which triggers the same OnRecord*
// hook chain a normal collection REST call would.
func pbRecordsCRUDHandler(app core.App, collection string) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		// Identify the resource by stripping the
		// /memos/api/ prefix and the collection
		// name from the path. The remainder is the
		// resource id (e.g. "users/alice" -> "alice")
		// or "" for the collection root.
		rest := e.Request.URL.Path
		const mount = "/memos/api/"
		if !strings.HasPrefix(rest, mount) {
			return crudError(e, http.StatusNotFound, "not found")
		}
		rest = rest[len(mount):]
		// rest is now "users" or "users/{id}" or
		// "users/{id}/{sub}/{more}". The first
		// segment is the collection name; we
		// already know it from the table so
		// everything after is the resource id.
		if !strings.HasPrefix(rest, collection) {
			return crudError(e, http.StatusNotFound, "not found")
		}
		resourceID := strings.TrimPrefix(rest, collection)
		resourceID = strings.TrimPrefix(resourceID, "/")

		switch e.Request.Method {
		case http.MethodGet:
			if resourceID == "" {
				return crudList(e, app, collection)
			}
			return crudGet(e, app, collection, resourceID)
		case http.MethodPost:
			return crudCreate(e, app, collection)
		case http.MethodPatch:
			return crudUpdate(e, app, collection, resourceID)
		case http.MethodDelete:
			return crudDelete(e, app, collection, resourceID)
		default:
			return crudError(e, http.StatusMethodNotAllowed, "method not allowed")
		}
	}
}

// crudList returns a Memos-shape paginated list of
// records in the collection. The query parameters
// `page`, `per_page`, `filter`, and `sort` are
// honoured. Auth and rule check are PB's
// responsibility; the handler only translates the
// HTTP shape.
func crudList(e *core.RequestEvent, app core.App, collection string) error {
	page, perPage, err := paginationFromQuery(e, 30, 100)
	if err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}
	q := e.Request.URL.Query()
	filter := q.Get("filter")
	sort := q.Get("sort")
	records, err := app.FindRecordsByFilter(collection, filter, sort, perPage, (page-1)*perPage, nil)
	if err != nil {
		return crudError(e, http.StatusInternalServerError, "find failed")
	}
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return crudError(e, http.StatusNotFound, "collection not found")
	}

	// The query cannot carry the access rule — PocketBase's filter
	// grammar has no way to express one — so the rule is evaluated
	// per row. A record the caller may not read is dropped.
	permitted, err := filterAccessibleRecords(app, e, coll, records, coll.ListRule)
	if err != nil {
		return crudError(e, http.StatusInternalServerError, "access check failed")
	}

	// The EXPANSIONS are applied to the PERMITTED rows, and they are
	// applied by PocketBase's own machinery: `ExpandRecords` reads the
	// relation ids off each row, fetches the related rows in ONE query
	// for the whole page, and — through the fetch function — applies the
	// related collection's VIEW RULE, so a relation the caller may not
	// read is absent rather than exposed.
	//
	// Without this the response carried `"expand": {}` whatever the
	// client asked for: a 200 with a silently empty object, which is the
	// shape a client cannot tell from "the relation does not exist".
	if err := expandRecords(e, app, permitted); err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}

	items := make([]map[string]any, 0, len(permitted))
	for _, r := range permitted {
		items = append(items, recordToJSON(r, e.Auth))
	}
	return e.JSON(http.StatusOK, map[string]any{
		"items": items,
		"page":  page,
		// The total counts the PERMITTED records only. A raw count
		// would tell the caller how many records they cannot see.
		"per_page":    perPage,
		"total_items": len(items),
	})
}

// expandRecords applies the request's `?expand=` to the given rows.
//
// It is PocketBase's own expansion: `app.ExpandRecords` reads the relation
// ids off each row, fetches the related rows in ONE query for the whole
// page, and — through the fetch function — applies the related collection's
// VIEW RULE, so a relation the caller may not read is absent rather than
// exposed.
//
// **THE EXPANSIONS ARE PASSED EXPLICITLY, NOT READ FROM THE REQUEST BY THE
// FRAMEWORK.** `apis.EnrichRecords` would take them from
// `RequestInfo.Query`, and that map holds only the FIRST value of every
// parameter (`core/event_request.go:130-136`) — so `?expand=author` and
// `?expand=space` would expand `author` and drop `space`. A client that
// asked for two relations must not silently get one.
//
// The fetch function is the framework's own `expandFetch`, which is
// unexported; this one is the same policy: the related collection's view
// rule is applied to the fetched rows, and an auth row's email stays hidden
// from everybody but its owner and a superuser.
func expandRecords(e *core.RequestEvent, app core.App, records []*core.Record) error {
	if len(records) == 0 {
		return nil
	}

	expands := requestedExpands(e)
	if len(expands) == 0 {
		return nil
	}

	info, err := e.RequestInfo()
	if err != nil {
		return err
	}

	failed := app.ExpandRecords(records, expands, expandFetch(app, info))
	if len(failed) > 0 {
		// The framework treats a failed expansion as best-effort (it logs
		// it), because for its own collection API the expansion is a
		// convenience. Here the client ASKED for it: a client that asked
		// for `?expand=author` and got `{}` cannot tell that from a
		// relation that does not exist — so the failure is the answer.
		return errors.Errorf("failed to expand %q", firstFailedExpand(failed))
	}

	return nil
}

// firstFailedExpand names the first expansion that failed.
func firstFailedExpand(failed map[string]error) string {
	for name := range failed {
		return name
	}
	return ""
}

// expandFetch is the fetch function PocketBase's own expansion uses.
//
// It is the framework's `apis.expandFetch` (unexported), reproduced here
// because this package needs the same POLICY: the related collection's view
// rule decides which related rows may travel, and the fetched rows are
// themselves resolved against the request's auth (an auth row's email is
// visible to its owner and to a superuser only).
//
// The rows are fetched with `FindRecordsByIds` — ONE query for the whole
// page, which is the point of the framework's expansion.
func expandFetch(app core.App, info *core.RequestInfo) core.ExpandFetchFunc {
	// A shallow clone with an "expand" context, exactly as the framework
	// does: the fetched rows are evaluated with the EXPAND context, so a
	// rule that reads `@request.context` sees the expansion rather than
	// the original request.
	clone := *info
	clone.Context = core.RequestInfoContextExpand

	return func(relCollection *core.Collection, relIds []string) ([]*core.Record, error) {
		records, err := app.FindRecordsByIds(relCollection.Id, relIds, func(q *dbx.SelectQuery) error {
			if clone.Auth != nil && clone.Auth.IsSuperuser() {
				return nil // superusers can access everything
			}

			if relCollection.ViewRule == nil {
				return errors.Errorf("only superusers can view collection %q records", relCollection.Name)
			}

			if *relCollection.ViewRule != "" {
				resolver := core.NewRecordFieldResolver(app, relCollection, &clone, true)

				expr, err := search.FilterData(*(relCollection.ViewRule)).BuildExpr(resolver)
				if err != nil {
					return err
				}

				q.AndWhere(expr)

				return resolver.UpdateQuery(q)
			}

			return nil
		})
		if err != nil {
			return nil, err
		}

		// The fetched rows are resolved against the request's auth, the
		// same way the framework resolves them: an auth row's email is
		// visible to its owner and to a superuser only.
		for _, record := range records {
			record.IgnoreEmailVisibility(clone.Auth != nil && clone.Auth.Id == record.Id)
		}

		return records, nil
	}
}

// requestedExpands reads the `?expand=` parameter.
//
// PocketBase's own spelling is a comma-separated list of relation paths
// (`author`, `space`, `author.groups`), and the parameter may also arrive
// repeated. Both are read, because a client that asks for two relations
// must not silently get one.
func requestedExpands(e *core.RequestEvent) []string {
	if e == nil || e.Request == nil {
		return nil
	}

	query := e.Request.URL.Query()

	var expands []string
	for _, raw := range query["expand"] {
		for _, name := range strings.Split(raw, ",") {
			name = strings.TrimSpace(name)
			if name != "" {
				expands = append(expands, name)
			}
		}
	}

	return expands
}

// crudGet returns a single record by id.
func crudGet(e *core.RequestEvent, app core.App, collection, id string) error {
	rec, err := app.FindRecordById(collection, id)
	if err != nil {
		return crudError(e, http.StatusNotFound, "record not found")
	}
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return crudError(e, http.StatusNotFound, "collection not found")
	}
	ok, err := canAccessRecord(app, e, rec, coll.ViewRule)
	if err != nil {
		return crudError(e, http.StatusInternalServerError, "access check failed")
	}
	if !ok {
		// 404, not 403: a 403 would confirm that the record
		// exists, which is the very thing the rule hides.
		return crudError(e, http.StatusNotFound, "record not found")
	}

	// The EXPANSIONS are applied to the PERMITTED row, by the same
	// helper the list uses: PocketBase's own expansion, with the related
	// collection's view rule applied to every fetched row.
	if err := expandRecords(e, app, []*core.Record{rec}); err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}

	return e.JSON(http.StatusOK, recordToJSON(rec, e.Auth))
}

// crudCreate reads a JSON body and saves a new record.
//
// The body is read under `guard`'s ceiling rather than
// `io.ReadAll`: a buffered body is an allocation the size of the
// request, and PocketBase's global `BodyLimit` (32 MiB) is far more
// than a 256 MB machine can survive a few of. A body over the ceiling
// is refused with 413 before a record is built.
func crudCreate(e *core.RequestEvent, app core.App, collection string) error {
	body, err := guard.ReadBodyDefault(e.Request)
	if err != nil {
		if guard.IsBodyTooLarge(err) {
			return crudError(e, http.StatusRequestEntityTooLarge, "request body too large")
		}
		return crudError(e, http.StatusBadRequest, "could not read body")
	}
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return crudError(e, http.StatusNotFound, "collection not found")
	}
	rec := core.NewRecord(coll)
	if err := recordFromJSON(rec, body); err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}
	// Stamp the creator for `users` (Memos uses
	// the auth record as username; for non-users
	// the caller's id may be a foreign key).
	if e.Auth != nil {
		if rec.Collection().Name == "users" {
			rec.Set("username", e.Auth.GetString("username"))
		}
	}
	if err := app.Save(rec); err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}
	return e.JSON(http.StatusOK, recordToJSON(rec, e.Auth))
}

// crudUpdate reads a JSON body and updates an existing
// record. Only the fields the body contains are touched
// (a partial update).
//
// The body is read under `guard`'s ceiling for the same reason as
// crudCreate: an unbounded buffer is an allocation the size of the
// request, and a few concurrent ones exhaust a small machine.
func crudUpdate(e *core.RequestEvent, app core.App, collection, id string) error {
	body, err := guard.ReadBodyDefault(e.Request)
	if err != nil {
		if guard.IsBodyTooLarge(err) {
			return crudError(e, http.StatusRequestEntityTooLarge, "request body too large")
		}
		return crudError(e, http.StatusBadRequest, "could not read body")
	}
	rec, err := app.FindRecordById(collection, id)
	if err != nil {
		return crudError(e, http.StatusNotFound, "record not found")
	}
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return crudError(e, http.StatusNotFound, "collection not found")
	}
	ok, err := canAccessRecord(app, e, rec, coll.UpdateRule)
	if err != nil {
		return crudError(e, http.StatusInternalServerError, "access check failed")
	}
	if !ok {
		// 404, not 403 — see crudGet.
		return crudError(e, http.StatusNotFound, "record not found")
	}
	if err := recordFromJSON(rec, body); err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}
	if err := app.Save(rec); err != nil {
		return crudError(e, http.StatusBadRequest, err.Error())
	}
	return e.JSON(http.StatusOK, recordToJSON(rec, e.Auth))
}

// crudDelete removes a record by id. Returns 204 on
// success and 404 on missing. The PB OnRecordAfter*
// hooks fire exactly as they would for a normal
// /api/collections/{name}/records/{id} DELETE.
func crudDelete(e *core.RequestEvent, app core.App, collection, id string) error {
	rec, err := app.FindRecordById(collection, id)
	if err != nil {
		return crudError(e, http.StatusNotFound, "record not found")
	}
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		return crudError(e, http.StatusNotFound, "collection not found")
	}
	ok, err := canAccessRecord(app, e, rec, coll.DeleteRule)
	if err != nil {
		return crudError(e, http.StatusInternalServerError, "access check failed")
	}
	if !ok {
		// 404, not 403 — see crudGet.
		return crudError(e, http.StatusNotFound, "record not found")
	}
	if err := app.Delete(rec); err != nil {
		return crudError(e, http.StatusInternalServerError, err.Error())
	}
	return e.JSON(http.StatusOK, map[string]any{"deleted": true})
}

// recordToJSON projects a *core.Record into the
// Memos-shape map. The fields and values are
// exactly the JSON shape the upstream Memos API
// emitted for a record: id, created, updated, the
// collection-defined fields, and an empty
// "expand" object the client can fill with
// ?expand=field requests.
//
// The projection delegates to PocketBase's own
// [core.Record.PublicExport], which redacts the
// fields PB considers unsafe for a public response:
//
//   - `password` — always deleted
//   - `tokenKey`  — always deleted; it is half of the
//     JWT signing key (core/record_tokens.go), so
//     exposing it would let an attacker mint tokens
//   - `email`    — deleted unless the record's
//     `emailVisibility` is true
//   - every field marked `Hidden: true` — e.g. the
//     `token_hash` of a personal access token and the
//     `signing_secret` of a webhook
//
// A hand-rolled field walk leaks all of them: the
// previous implementation projected EVERY collection
// field through rec.Get() and returned the raw
// values, so an anonymous GET on /memos/api/users
// returned every user's email, tokenKey and password
// hash.
//
// viewer is the authenticated caller (nil for an
// anonymous request). The record's owner always sees
// their own email, which is what PocketBase's own
// record API does (apis/record_helpers.go:465); every
// other record's email is governed by the
// `emailVisibility` flag.
func recordToJSON(rec *core.Record, viewer *core.Record) map[string]any {
	// Project a copy: IgnoreEmailVisibility mutates the record, and
	// the same record is projected more than once (a list projects
	// every row; the owner check and the export must not leak into
	// each other). Fresh() resets the visibility flags and keeps the
	// current field values.
	//
	// **THE EXPANSION IS CARRIED OVER.** `Fresh()` rebuilds the copy
	// from the record's ORIGINAL data, and the expansion lives beside
	// it — so a copy made by `Fresh()` has NO expansion, and the
	// `?expand=` the client asked for would be dropped on the floor
	// here, after the expansion had been paid for. `SetExpand` puts it
	// back.
	fresh := rec.Fresh()
	fresh.SetExpand(rec.Expand())

	if viewer != nil && viewer.Id == rec.Id {
		// The owner sees their own email.
		fresh.IgnoreEmailVisibility(true)
	}
	out := fresh.PublicExport()

	// PublicExport omits `expand` when the record has no
	// expansion, but the Memos clients expect the key to
	// be present (they fill it from ?expand=field).
	if _, ok := out[core.FieldNameExpand]; !ok {
		out[core.FieldNameExpand] = map[string]any{}
	}

	// THE ACCOUNT CARRIES ITS AVATAR AS A URL, AND BOTH SURFACES MUST AGREE.
	//
	// The `users` collection's `avatar` is a PocketBase FileField, so
	// `PublicExport` emits the FILE NAME — a value the client cannot
	// fetch. The Connect surface publishes the same account with a
	// computed `avatar_url` (the `/file/users/{id}/avatar` route, which
	// applies the same authorization as the rest of the public file
	// surface). One account with two shapes is the divergence this
	// projection exists to close: a client that reads `avatar_url` from
	// one surface and not the other draws a broken image.
	//
	// The key is present even when the account has no avatar: the Memos
	// contract's field is a string, and an absent key is not the same
	// statement as an empty one.
	if rec.Collection().Name == "users" {
		out["avatar_url"] = avatarURLFor(rec)
	}

	// PublicExport renders the autodate fields through
	// their own MarshalJSON, which formats them as
	// "2006-01-02 15:04:05.000Z" — the same layout
	// rec.GetDateTime(...).String() produces, so the
	// values need no adjustment.
	return out
}

// avatarURLFor returns the URL that serves an account's avatar.
//
// It is the same URL the Connect surface publishes (`pb/connect/users.go`):
// the `/file/users/{id}/avatar` route, which applies the same
// authorization as the rest of the public file surface. PocketBase's native
// `/api/files/users/...` route is not used: the `users.avatar` field is not
// `Protected`, so the native route serves the bytes to anybody who knows the
// id, and it would bypass the caller token the `ViewRule` expects.
//
// An account with no avatar answers an empty string — the client falls back
// to its initials.
func avatarURLFor(rec *core.Record) string {
	if rec == nil {
		return ""
	}

	// `avatar` is a single-file FileField; read the first (only) entry
	// from the slice PocketBase stores in the column.
	if len(rec.GetStringSlice("avatar")) == 0 {
		return ""
	}

	return "/file/users/" + rec.Id + "/avatar"
}

// recordFromJSON applies a JSON object's keys to a
// *core.Record. Unknown fields are silently dropped
// (PB rejects them on save otherwise). Missing
// fields are left at the record's zero value.
func recordFromJSON(rec *core.Record, body []byte) error {
	var fields map[string]any
	if err := jsonUnmarshal(body, &fields); err != nil {
		return errors.New("invalid JSON body")
	}
	for k, v := range fields {
		if k == "id" || k == "created" || k == "updated" || k == "expand" || k == "collectionId" || k == "collectionName" {
			continue
		}
		// Confirm the field exists on the
		// collection; PB will reject unknown
		// fields on save and we want a
		// cleaner 400.
		found := false
		for _, f := range rec.Collection().Fields {
			if f.GetName() == k {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		rec.Set(k, v)
	}
	return nil
}

// jsonUnmarshal is a thin wrapper so the imports
// stay readable when this file is the only
// JSON-aware surface in the package.
func jsonUnmarshal(body []byte, v any) error {
	return jsonStdUnmarshal(body, v)
}

// crudError writes a Memos-shape JSON error and
// returns nil so the handler chain completes.
func crudError(e *core.RequestEvent, status int, message string) error {
	e.Response.Header().Set("Content-Type", "application/json")
	e.Response.WriteHeader(status)
	// Memos uses {code, message} for transport
	// errors. Map HTTP status to a small set of
	// numeric codes (the Memos frontend only
	// consults the body, not the code, but the
	// upstream wire shape keeps the field).
	var code int
	switch status {
	case http.StatusBadRequest:
		code = 3
	case http.StatusUnauthorized:
		code = 16
	case http.StatusForbidden:
		code = 7
	case http.StatusNotFound:
		code = 5
	case http.StatusMethodNotAllowed:
		code = 12
	default:
		code = 13
	}
	_, _ = io.WriteString(e.Response,
		fmt.Sprintf(`{"code":%d,"message":%q}`, code, message))
	return nil
}
