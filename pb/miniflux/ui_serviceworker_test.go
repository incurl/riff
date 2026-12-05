package miniflux

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The service worker, which reported two console errors.
//
//  1. `OFFLINE_URL is not defined` — the worker referenced a constant nothing
//     defined, so its install handler threw and it never installed.
//  2. The scope. A worker controls requests only under its scope, and the default
//     is the directory it was served from: `/flux/js/<checksum>/`, which covers no
//     page. Asking for the reader's base path instead is REFUSED unless the response
//     carries `Service-Worker-Allowed`, so the request and the grant are two halves
//     of one thing.
//
// Both failures are silent in the browser — the registration's `.catch` logs and the
// page carries on — which is why this is worth a test rather than an eyeball.

var serviceWorkerURLPattern = regexp.MustCompile(`data-service-worker-url="([^"]+)"`)
var serviceWorkerScopePattern = regexp.MustCompile(`data-service-worker-scope="([^"]+)"`)

// TestServiceWorker_IsServedWithAGrantedScope follows the browser's path: read the
// URL off the page, then fetch it.
func TestServiceWorker_IsServedWithAGrantedScope(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/unread")
	require.Equal(t, http.StatusOK, recorder.Code)

	urlMatch := serviceWorkerURLPattern.FindStringSubmatch(body)
	require.Len(t, urlMatch, 2, "the page must publish the worker URL")

	scopeMatch := serviceWorkerScopePattern.FindStringSubmatch(body)
	require.Len(t, scopeMatch, 2, "the page must publish the worker scope")
	assert.Equal(t, "/flux/", scopeMatch[1], "the scope is the reader's base path, not the script directory")

	// Fetch the worker the way the browser does.
	request := httptest.NewRequest(http.MethodGet, urlMatch[1], nil)
	request.AddCookie(session)
	workerRecorder := httptest.NewRecorder()
	mux.ServeHTTP(workerRecorder, request)

	require.Equal(t, http.StatusOK, workerRecorder.Code, workerRecorder.Body.String())

	// THE GRANT. Without it the browser rejects the scope with a SecurityError.
	assert.Equal(t, "/flux/", workerRecorder.Header().Get("Service-Worker-Allowed"),
		"the worker must be allowed the scope it registers with")

	// THE DEFINITION THAT WAS MISSING.
	script := workerRecorder.Body.String()
	assert.Contains(t, script, "OFFLINE_URL=new URL",
		"the worker referenced OFFLINE_URL without ever defining it")
	assert.Contains(t, script, "self.registration.scope",
		"the offline URL must be resolved against the scope, not hardcoded to /offline")
}

// TestServiceWorker_TheOfflinePageIsRouted pins that the URL the worker caches
// actually answers.
func TestServiceWorker_TheOfflinePageIsRouted(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)

	// Anonymous on purpose: the service worker caches this page while the reader is
	// signed in, and serves it back when the network is gone — possibly after the
	// session has expired.
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/offline", nil))

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}
