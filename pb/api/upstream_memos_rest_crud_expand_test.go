package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// `?expand=` on the Memos REST surface.
//
// The shim answered every request with `"expand": {}` — whatever the client
// asked for. A client that asked for a relation and got an empty object
// cannot tell that from "the relation does not exist", and the response is a
// 200 either way: the silent-wrong-shape class this log keeps recording.
//
// These tests pin the three things that matter: the relation TRAVELS, the
// expanded row keeps the framework's own visibility rules, and a client that
// asks for something that cannot be expanded is told rather than given an
// empty object.
//
// `attachments.memo` is the relation under test: `attachments` is served by
// the `pb_records_crud` flavour, and its `memo` column is a relation to
// `memos`.

// seedExpandMemo seeds a PUBLIC memo authored by the given account and
// returns it.
func seedExpandMemo(t *testing.T, app core.App, authorID string) *core.Record {
	t.Helper()

	memos, err := app.FindCollectionByNameOrId("memos")
	require.NoError(t, err)

	memo := core.NewRecord(memos)
	memo.Set("author", authorID)
	memo.Set("content", "a memo")
	memo.Set("visibility", "PUBLIC")
	memo.Set("type", "note")
	require.NoError(t, app.Save(memo))

	return memo
}

// TestPbRecordsCRUD_ExpandCarriesTheRelation pins that `?expand=memo`
// answers with the related row.
func TestPbRecordsCRUD_ExpandCarriesTheRelation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	mux := makeTestRouter(t, app)

	author := seedAuditUser(t, app, "expandowner")
	memo := seedExpandMemo(t, app, author.Id)

	attachments, err := app.FindCollectionByNameOrId("attachments")
	require.NoError(t, err)

	attachment := core.NewRecord(attachments)
	attachment.Set("memo", memo.Id)
	require.NoError(t, app.Save(attachment))

	req := httptest.NewRequest(http.MethodGet, "/memos/api/attachments?expand=memo", nil)
	req = req.WithContext(contextWithViewer(req.Context(), author))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	body := map[string]any{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	items, ok := body["items"].([]any)
	require.True(t, ok, "the list must carry items: %s", w.Body.String())
	require.Len(t, items, 1, "one attachment was seeded")

	item, ok := items[0].(map[string]any)
	require.True(t, ok, "an item must be an object: %v", items[0])

	expand, ok := item["expand"].(map[string]any)
	require.True(t, ok, "the item must carry an expand object: %v", item)
	require.NotEmpty(t, expand, "the expansion must not be empty: %v", item)

	expanded, ok := expand["memo"].(map[string]any)
	require.True(t, ok, "the memo must be expanded: %v", expand)
	assert.Equal(t, memo.Id, expanded["id"], "the expanded row is the memo")
}

// TestPbRecordsCRUD_ExpandRefusesAnImpossibleExpansion pins that a client
// that asks for something that cannot be expanded is TOLD.
//
// The framework treats a failed expansion as best-effort (it logs it), because
// for its own collection API the expansion is a convenience. Here the client
// ASKED for it: a client that asked for `?expand=nonsense` and got `{}`
// cannot tell that from a relation that does not exist — so the failure is
// the answer.
func TestPbRecordsCRUD_ExpandRefusesAnImpossibleExpansion(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	mux := makeTestRouter(t, app)

	author := seedAuditUser(t, app, "expandbad")
	memo := seedExpandMemo(t, app, author.Id)

	attachments, err := app.FindCollectionByNameOrId("attachments")
	require.NoError(t, err)

	attachment := core.NewRecord(attachments)
	attachment.Set("memo", memo.Id)
	require.NoError(t, app.Save(attachment))

	req := httptest.NewRequest(http.MethodGet, "/memos/api/attachments?expand=nonsense", nil)
	req = req.WithContext(contextWithViewer(req.Context(), author))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code,
		"an expansion that cannot be honoured must be refused: %s", w.Body.String())
}

// TestPbRecordsCRUD_ExpandHonoursTheRelatedViewRule pins that the expansion
// applies the RELATED collection's view rule.
//
// The expanded rows are fetched by PocketBase's own expansion, whose fetch
// function applies the related collection's view rule. A relation the caller
// may not read is therefore ABSENT — not exposed.
//
// A PRIVATE memo is the subject: its author may read it, another member may
// not, so the expansion of the same attachment differs by CALLER.
func TestPbRecordsCRUD_ExpandHonoursTheRelatedViewRule(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	mux := makeTestRouter(t, app)

	author := seedAuditUser(t, app, "expandprivate")
	other := seedAuditUser(t, app, "expandstranger")

	memos, err := app.FindCollectionByNameOrId("memos")
	require.NoError(t, err)

	memo := core.NewRecord(memos)
	memo.Set("author", author.Id)
	memo.Set("content", "a private memo")
	memo.Set("visibility", "PRIVATE")
	memo.Set("type", "note")
	require.NoError(t, app.Save(memo))

	attachments, err := app.FindCollectionByNameOrId("attachments")
	require.NoError(t, err)

	attachment := core.NewRecord(attachments)
	attachment.Set("memo", memo.Id)
	require.NoError(t, app.Save(attachment))

	// The AUTHOR sees the memo, so the expansion carries it.
	req := httptest.NewRequest(http.MethodGet, "/memos/api/attachments?expand=memo", nil)
	req = req.WithContext(contextWithViewer(req.Context(), author))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	body := map[string]any{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	items, ok := body["items"].([]any)
	require.True(t, ok, "the list must carry items: %s", w.Body.String())
	require.Len(t, items, 1, "the author sees the attachment")

	item := items[0].(map[string]any)
	expand := item["expand"].(map[string]any)
	_, carried := expand["memo"]
	assert.True(t, carried, "the author may read the memo, so it travels: %v", expand)

	// The STRANGER may read neither the attachment nor the memo, so the
	// list is empty for them — and the rule that matters is the RELATED
	// collection's: the memo is not expanded for a caller who may not
	// read it.
	req = httptest.NewRequest(http.MethodGet, "/memos/api/attachments?expand=memo", nil)
	req = req.WithContext(contextWithViewer(req.Context(), other))
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	body = map[string]any{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	items, ok = body["items"].([]any)
	require.True(t, ok, "the list must carry items: %s", w.Body.String())
	assert.Empty(t, items, "a caller who may not read the attachment sees none: %v", items)
}

// TestPbRecordsCRUD_TheAccountCarriesItsAvatarAsAURL pins that the REST
// surface publishes the account's avatar the way the Connect surface does.
//
// The `users` collection's `avatar` is a PocketBase FileField, so
// `PublicExport` emits the FILE NAME — a value the client cannot fetch. The
// Connect surface publishes the same account with a computed `avatar_url`.
// One account with two shapes is a broken image in whichever client reads
// the surface that lacks it.
func TestPbRecordsCRUD_TheAccountCarriesItsAvatarAsAURL(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	rec := core.NewRecord(users)
	rec.Set("username", "avatarless")
	rec.Set("email", "avatarless@example.test")
	rec.SetPassword("audit-password-123")
	require.NoError(t, app.Save(rec))

	out := recordToJSON(rec, nil)

	// The key is PRESENT even without an avatar: an absent key is not the
	// same statement as an empty one.
	require.Contains(t, out, "avatar_url", "the account must carry the avatar URL")
	assert.Equal(t, "", out["avatar_url"], "an account without an avatar answers an empty URL")

	// With an avatar, the URL is the one the file surface serves.
	rec.Set("avatar", "avatar.png")
	out = recordToJSON(rec, nil)
	assert.Equal(t, "/file/users/"+rec.Id+"/avatar", out["avatar_url"],
		"the avatar URL must be the one the file surface serves")
}
