package miniflux

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The mounted surface: that the module actually routes, and that its gate holds.

// mountTestModule registers the module on a real router and returns the built
// handler, so a request travels the same path it does in production.
func mountTestModule(t *testing.T, app core.App) http.Handler {
	t.Helper()

	require.NoError(t, Register(app, Options{Version: "test-version"}))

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

// newSuperuserToken creates a superuser and returns a valid auth token.
func newSuperuserToken(t *testing.T, app core.App) string {
	t.Helper()

	collection, err := app.FindCachedCollectionByNameOrId("_superusers")
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("email", "admin@example.org")
	record.Set("password", "a-very-long-password-1")
	require.NoError(t, app.Save(record))

	token, err := record.NewAuthToken()
	require.NoError(t, err)
	return token
}

// TestMount_TheHealthcheckAnswers pins the public probe.
func TestMount_TheHealthcheckAnswers(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/healthcheck", nil))

	require.Equal(t, http.StatusOK, recorder.Code, "got body %q", recorder.Body.String())

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, "ok", body["status"])
	assert.Equal(t, "test-version", body["version"])
}

// TestMount_TheStatusRefusesAnAnonymousCaller pins the gate.
//
// 403, not 404: the endpoint's existence is not the secret, the numbers are.
// Hiding it would only make an operator think it was not mounted.
func TestMount_TheStatusRefusesAnAnonymousCaller(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/status", nil))

	assert.Equal(t, http.StatusForbidden, recorder.Code, "got body %q", recorder.Body.String())
}

// TestMount_TheStatusAnswersAnAdministrator pins the whole path: the route, the
// gate, and the report's shape.
func TestMount_TheStatusAnswersAnAdministrator(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	token := newSuperuserToken(t, app)

	request := httptest.NewRequest(http.MethodGet, "/flux/status", nil)
	request.Header.Set("Authorization", "Bearer "+token)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, "got body %q", recorder.Body.String())

	var report StatusReport
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &report))

	assert.True(t, report.Enabled, "the poller is on by default")
	assert.Equal(t, "test-version", report.Version)
	assert.Equal(t, "round_robin", report.Scheduler.Scheduler)
	assert.Equal(t, 0, report.Feeds.Total)
}

// TestMount_ARegisteredFeedShowsInTheStatus pins that the report reads the real
// collections and not a cached snapshot.
func TestMount_ARegisteredFeedShowsInTheStatus(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	token := newSuperuserToken(t, app)

	request := httptest.NewRequest(http.MethodGet, "/flux/status", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, "got body %q", recorder.Body.String())

	var report StatusReport
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &report))
	assert.Equal(t, 1, report.Feeds.Total)
}
