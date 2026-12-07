package inkos

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
	"github.com/incurl/riff/pb/inkos/core/state"
	_ "github.com/incurl/riff/pb/migrations"
)

// newTestApp boots a real PocketBase app with this instance's migrations, so the
// inkos_* collections exist exactly as they will in production.
func newTestApp(t *testing.T) core.App {
	t.Helper()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "riff_inkos_test",
	})
	testutil.CloseApp(t, app)

	require.NoError(t, app.Bootstrap())
	testutil.DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations())

	return app
}

// newTestUser creates a `users` record and returns it with an auth token.
func newTestUser(t *testing.T, app core.App, username string) (*core.Record, string) {
	t.Helper()

	collection, err := app.FindCachedCollectionByNameOrId("users")
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("username", username)
	record.Set("email", username+"@example.org")
	record.Set("password", "a-very-long-password-1")
	record.Set("passwordConfirm", "a-very-long-password-1")
	require.NoError(t, app.Save(record))

	token, err := record.NewAuthToken()
	require.NoError(t, err)

	return record, token
}

// mountTestModule registers the module and returns the built mux.
func mountTestModule(t *testing.T, app core.App) http.Handler {
	t.Helper()

	require.NoError(t, Register(app, Options{Version: "test-version"}))

	return buildMuxFor(t, app)
}

// buildMuxFor builds the router's mux after the modules have registered.
//
// It is separate from mountTestModule so a test that needs the MODULE ITSELF (to
// publish a progress event) can register it and still get a mux.
func buildMuxFor(t *testing.T, app core.App) http.Handler {
	t.Helper()

	baseRouter, err := apis.NewRouter(app)
	require.NoError(t, err)

	serveEvent := new(core.ServeEvent)
	serveEvent.App = app
	serveEvent.Router = baseRouter

	var mux http.Handler
	require.NoError(t, app.OnServe().Trigger(serveEvent, func(e *core.ServeEvent) error {
		built, err := e.Router.BuildMux()
		if err != nil {
			return err
		}
		mux = built
		return nil
	}))

	require.NotNil(t, mux)
	return mux
}

// call performs one request with a bearer token.
func call(t *testing.T, mux http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()

	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}

	request := httptest.NewRequest(method, path, reader)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	return recorder
}

// decode reads a JSON body into a map.
func decode(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()

	var payload map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload), recorder.Body.String())

	return payload
}

// TestModule_TheHealthEndpointIsPublic pins that the mount is alive without a
// credential. A liveness probe that needs a token is a probe nobody can run.
func TestModule_TheHealthEndpointIsPublic(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := call(t, mux, http.MethodGet, "/ink/health", "", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	payload := decode(t, recorder)
	assert.Equal(t, "ok", payload["status"])
	assert.Equal(t, "/ink", payload["prefix"])
}

// TestModule_AnonymousCallersAreRefused pins that the API is behind PocketBase's
// auth, not behind a second system.
func TestModule_AnonymousCallersAreRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	for _, path := range []string{"/ink/api/books"} {
		recorder := call(t, mux, http.MethodGet, path, "", "")
		assert.Equal(t, http.StatusUnauthorized, recorder.Code,
			"%s must refuse an anonymous caller; got %d %s", path, recorder.Code, recorder.Body.String())
	}

	// And a write is refused too: a read-only guard would let an anonymous caller
	// mint books that nobody owns.
	recorder := call(t, mux, http.MethodPost, "/ink/api/books", "", `{"title":"Anonymous"}`)
	assert.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
}

// TestModule_AFileRoundTripIsTheWholePoint drives the pipeline's persistence
// contract end to end: a book is registered, its TRUTH lands on disk under
// pb_data/storage/inkos/books/<id>/ in InkOS's layout, a patch moves it, and a
// rollback puts it back.
func TestModule_AFileRoundTripIsTheWholePoint(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token,
		`{"title":"The Long Road","language":"en"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString, "the response must carry the book id as a string")
	require.NotEmpty(t, bookID)

	// --- the folder, in InkOS's layout ---------------------------------
	bookDir := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)
	for _, relative := range []string{
		"story/state/manifest.json",
		"story/state/current_state.json",
		"story/state/hooks.json",
		"story/state/chapter_summaries.json",
		"story/current_state.md",
		"story/pending_hooks.md",
		"story/chapter_summaries.md",
	} {
		assert.FileExists(t, filepath.Join(bookDir, filepath.FromSlash(relative)),
			"the truth must live on disk at %s", relative)
	}

	// --- a fresh book is chapter 0 -------------------------------------
	stateResponse := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/state", token, "")
	require.Equal(t, http.StatusOK, stateResponse.Code, stateResponse.Body.String())

	manifest, isMap := decode(t, stateResponse)["manifest"].(map[string]any)
	require.True(t, isMap, "the state must carry a manifest object")
	require.NotNil(t, manifest)
	assert.Equal(t, float64(0), manifest["lastAppliedChapter"])

	// --- apply a patch --------------------------------------------------
	deltaResponse := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/delta", token, `{
		"delta": {
			"chapter": 1,
			"factOps": {"upsert": [{"subject": "Alice", "predicate": "trusts", "object": "Bob"}], "expire": []},
			"hookOps": {"upsert": [], "mention": [], "resolve": [], "defer": []},
			"newHookCandidates": [],
			"chapterSummary": {"chapter": 1, "title": "The Road Begins", "characters": "Alice", "events": "she leaves", "stateChanges": "trusts Bob", "hookActivity": "none", "mood": "hopeful", "chapterType": "opening"}
		}
	}`)
	require.Equal(t, http.StatusOK, deltaResponse.Code, deltaResponse.Body.String())
	assert.Equal(t, float64(1), decode(t, deltaResponse)["last_applied_chapter"])

	// The fact reached the FILE, which is the only place it is allowed to live.
	onDisk, err := os.ReadFile(filepath.Join(bookDir, "story/state/current_state.json"))
	require.NoError(t, err)
	assert.Contains(t, string(onDisk), `"Alice"`)

	// --- the projection is derived, not authoritative -------------------
	projections := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/projections", token, "")
	require.Equal(t, http.StatusOK, projections.Code, projections.Body.String())
	assert.Contains(t, decode(t, projections)["current_state"], "Alice")

	// --- rollback restores chapter 0 ------------------------------------
	rollback := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/rollback/1", token, "")
	require.Equal(t, http.StatusOK, rollback.Code, rollback.Body.String())
	assert.Equal(t, float64(0), decode(t, rollback)["restored_chapter"])

	afterRollback, err := os.ReadFile(filepath.Join(bookDir, "story/state/current_state.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(afterRollback), `"Alice"`,
		"the rollback must remove the chapter's fact from the truth file")
}

// TestModule_ABookBelongsToOneAccount pins per-user isolation: another reader's
// book answers 404, never 403 — a 403 would confirm the id exists.
func TestModule_ABookBelongsToOneAccount(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, authorToken := newTestUser(t, app, "author")
	_, strangerToken := newTestUser(t, app, "stranger")

	created := call(t, mux, http.MethodPost, "/ink/api/books", authorToken, `{"title":"Private"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString, "the response must carry the book id as a string")
	require.NotEmpty(t, bookID)

	// The author sees it.
	own := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID, authorToken, "")
	assert.Equal(t, http.StatusOK, own.Code)

	// A stranger does not, on any verb.
	for _, probe := range []struct{ method, path, body string }{
		{http.MethodGet, "/ink/api/books/" + bookID, ""},
		{http.MethodGet, "/ink/api/books/" + bookID + "/state", ""},
		{http.MethodPost, "/ink/api/books/" + bookID + "/delta", `{"delta":{"chapter":1,"factOps":{"upsert":[],"expire":[]},"hookOps":{"upsert":[],"mention":[],"resolve":[],"defer":[]},"newHookCandidates":[]}}`},
	} {
		recorder := call(t, mux, probe.method, probe.path, strangerToken, probe.body)
		assert.Equal(t, http.StatusNotFound, recorder.Code,
			"%s %s must be a 404 for a book the caller does not own; got %d",
			probe.method, probe.path, recorder.Code)
	}

	// And the stranger's own listing is empty, not the author's.
	listed := call(t, mux, http.MethodGet, "/ink/api/books", strangerToken, "")
	require.Equal(t, http.StatusOK, listed.Code)
	assert.Equal(t, float64(0), decode(t, listed)["total"])
}

// TestModule_TheChapterRouteRefusesWithoutAModel pins the gate: a chapter request on
// an instance with no model configured is a 503 at the door, not a queued task that
// fills the failure list with work nobody could have completed.
func TestModule_TheChapterRouteRefusesWithoutAModel(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"No Model"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString, "the response must carry the book id as a string")
	require.NotEmpty(t, bookID)

	recorder := call(t, mux, http.MethodPost,
		"/ink/api/books/"+bookID+"/chapters/1/write", token, `{"brief":"begin"}`)

	assert.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "no model is configured")

	// Nothing was settled and nothing was queued.
	store, err := state.NewStore(filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)).Load()
	require.NoError(t, err)
	assert.Equal(t, 0, store.Manifest.LastAppliedChapter)
}

// moduleFor builds a module bound to the same app and data directory as the mounted
// one, so a test can call the module's own file-level helpers (writing a chapter,
// seeding a style) against the books the mounted routes created.
//
// It is a SEPARATE instance on purpose: the mounted module is reached only through
// the mux, and a test that needs both a real HTTP round trip and direct file access
// would otherwise have to re-derive the folder layout.
func moduleFor(t *testing.T, app core.App) *Module {
	t.Helper()

	return NewModule(app, Options{Version: "test-version"})
}
