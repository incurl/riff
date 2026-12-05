package miniflux

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The web interface, driven through the real router.
//
// These tests are the layer that catches what the Go unit tests cannot: a page
// whose template asks for a value nobody set renders a HELPER'S zero value rather
// than failing, and a route the templates link to that is not mounted answers the
// SPA shell with a 200.

// TestUI_TheLoginPageRenders pins the simplest full page.
func TestUI_TheLoginPageRenders(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/login", nil))

	require.Equal(t, http.StatusOK, recorder.Code, "got body %q", recorder.Body.String())

	body := recorder.Body.String()
	assert.Contains(t, body, "<form", "the login form must render")
	assert.Contains(t, body, `action="/flux/login"`, "the form must post to the mounted path")
	assert.Contains(t, body, `name="csrf"`, "the double-submit field must be present")
}

// TestUI_TheLoginPageCarriesItsScripts pins that the asset URLs the layout emits
// are the ones the module serves.
//
// The layout builds `/stylesheets/{checksum}/{theme}.css` and
// `/js/{checksum}/app.js`. If the checksum were missing, the URL would be a path
// with an empty segment — which is a 404 the browser reports as a missing
// stylesheet, and the page renders unstyled.
func TestUI_TheLoginPageCarriesItsScripts(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/login", nil))
	require.Equal(t, http.StatusOK, recorder.Code)

	body := recorder.Body.String()
	assert.Contains(t, body, "/flux/stylesheets/", "the stylesheet URL must be prefixed")
	assert.Contains(t, body, "/flux/js/", "the script URL must be prefixed")
	assert.NotContains(t, body, `/flux/stylesheets//`, "the checksum segment must not be empty")
}

// TestUI_TheStylesheetIsServed pins that the URL the page emitted actually
// answers, with an immutable cache header.
func TestUI_TheStylesheetIsServed(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	// Read the URL out of the page, so the test follows the app rather than
	// hardcoding a checksum that changes whenever the CSS does.
	pageRecorder := httptest.NewRecorder()
	mux.ServeHTTP(pageRecorder, httptest.NewRequest(http.MethodGet, "/flux/login", nil))
	require.Equal(t, http.StatusOK, pageRecorder.Code)

	body := pageRecorder.Body.String()
	start := strings.Index(body, "/flux/stylesheets/")
	require.GreaterOrEqual(t, start, 0, "the page must reference a stylesheet")
	rest := body[start:]
	end := strings.IndexAny(rest, `"'`)
	require.Greater(t, end, 0)
	stylesheetURL := rest[:end]

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, stylesheetURL, nil))

	require.Equal(t, http.StatusOK, recorder.Code, "GET %s", stylesheetURL)
	assert.Contains(t, recorder.Header().Get("Content-Type"), "text/css")
	assert.Contains(t, recorder.Header().Get("Cache-Control"), "immutable",
		"a checksummed asset must be immutable")
	assert.NotEmpty(t, recorder.Body.Bytes())
}

// TestUI_AStaleChecksumIsNotFound pins the cache-busting contract.
//
// Answering the current bytes under an OLD checksum would cache them for a year
// against a URL that promises the old ones.
func TestUI_AStaleChecksumIsNotFound(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/stylesheets/deadbeef/light_serif.css", nil))

	assert.Equal(t, http.StatusNotFound, recorder.Code)
}

// TestUI_TheUnreadPageRedirectsASignedOutReader pins the gate.
//
// A redirect, not a 401: this is a page, and a browser showing "unauthorized" is
// a dead end. The reader keeps their destination in `redirect_url`.
func TestUI_TheUnreadPageRedirectsASignedOutReader(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/unread", nil))

	assert.Equal(t, http.StatusFound, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Location"), "/flux/login")
	assert.Contains(t, recorder.Header().Get("Location"), "redirect_url=")
}

// TestUI_TheRootSendsASignedOutReaderToLogin pins the front door.
func TestUI_TheRootSendsASignedOutReaderToLogin(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/", nil))

	assert.Equal(t, http.StatusFound, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Location"), "/flux/login")
}

// TestUI_TheFaviconAnswers pins the route the browser asks for on its own.
func TestUI_TheFaviconAnswers(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/favicon.ico", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Content-Type"), "icon")
}

// TestUI_TheManifestAnswers pins the manifest the layout always links.
func TestUI_TheManifestAnswers(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/manifest.json", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Header().Get("Content-Type"), "manifest")
}
