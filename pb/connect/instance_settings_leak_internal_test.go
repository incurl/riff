package connect

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInstanceSettings_AnAnonymousCallerCannotReadTheRecords is the leak test for
// the COLLECTION route.
//
// The `instance_settings` collection shipped with PUBLIC rules ("") with the comment
// "so the SPA can read settings on first paint" — but the SPA reads instance settings
// through the Connect surface, and every in-process reader uses
// FindFirstRecordByFilter, which does not consult the rule engine. So the public
// rules served no reader at all and only exposed the payload:
//
//	GET /api/collections/instance_settings/records     (no credential)
//	200 {"items":[{"key":"AI","payload":{"api_key":"sk-SECRET-KEY"}}, ...]}
//
// The AI api_key, the S3 secret, the SMTP password and the download signing key were
// all world-readable.
func TestInstanceSettings_AnAnonymousCallerCannotReadTheRecords(t *testing.T) {
	app := newHookedApp(t)

	collection, err := app.FindCollectionByNameOrId("instance_settings")
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("key", "AI")
	record.Set("payload", `{"providers":[{"id":"openai","type":"OPENAI","api_key":"sk-SECRET-KEY"}]}`)
	require.NoError(t, app.Save(record))

	router, err := apis.NewRouter(app)
	require.NoError(t, err)

	serveEvent := new(core.ServeEvent)
	serveEvent.App = app
	serveEvent.Router = router

	var mux http.Handler
	require.NoError(t, app.OnServe().Trigger(serveEvent, func(e *core.ServeEvent) error {
		built, buildErr := e.Router.BuildMux()
		if buildErr != nil {
			return buildErr
		}
		mux = built
		return nil
	}))
	require.NotNil(t, mux)

	request := httptest.NewRequest(http.MethodGet, "/api/collections/instance_settings/records", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	// The rule filters the row OUT, and PocketBase answers 200 with an empty
	// list — that is how it scopes every restricted collection, so the STATUS
	// is not the question. The question is whether the secret is in the body.
	assert.NotContains(t, recorder.Body.String(), "sk-SECRET-KEY",
		"the API key must not appear in the response")
	assert.NotContains(t, recorder.Body.String(), "\"payload\"",
		"no row may be returned to an anonymous caller")
	assert.Contains(t, recorder.Body.String(), "\"totalItems\":0",
		"the rule must filter every row out")
}
