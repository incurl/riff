package flarum

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The "Tags" home-page option.
//
// The administrator picks the forum's front page on the Basics page, and
// upstream's tags extension offers the taxonomy as one of the choices.
// The option is a PATH, and the path is what the Basics page stores in
// the `default_route` setting.
//
// **THE PATH IS THE WHOLE CONTRACT.** The Basics page stores the path;
// the forum document publishes it as `defaultRoute`; the application
// matches it against the ROUTES to decide which one becomes the forum's
// front page. A path that names no route is a dead option — the Basics
// page offers it, the administrator picks it, and the forum falls back
// to the index page with no error anywhere.

// TestTags_TheForumDocumentPublishesTheChosenHomePage pins that the
// setting reaches the client.
//
// The forum document's `defaultRoute` is what the application reads, so
// a setting that never reaches it is an option that changes nothing.
func TestTags_TheForumDocumentPublishesTheChosenHomePage(t *testing.T) {
	app, handler := newTestForum(t)

	// Before anything is stored, the document names no particular page —
	// and the application falls back to its index route.
	recorder := do(t, handler, http.MethodGet, "/forum/api", "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "/", forumDocumentAttribute(t, recorder, "defaultRoute"),
		"an unset home page names no route, and the application uses its own")

	// The tags page, once the administrator picks it.
	setForumSetting(t, app, "default_route", "/tags")

	recorder = do(t, handler, http.MethodGet, "/forum/api", "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "/tags", forumDocumentAttribute(t, recorder, "defaultRoute"),
		"the chosen home page must reach the client")
}

// TestTags_TheHomePagePathIsTheRoutesPath pins that the option names a
// route that EXISTS.
//
// The option's path and the route's path live in two different bundles —
// the option in the admin one, the route in the forum one — and a
// mismatch is invisible until an administrator picks the option and the
// forum serves the index page instead.
//
// **THE ROUTE TABLE IS READ FROM THE BUNDLES, NOT COPIED.** The
// application matches `defaultRoute` against the routes the bundles
// register, so a copy of the table in the test would be a second source
// of truth — and it would be right until the route moved.
func TestTags_TheHomePagePathIsTheRoutesPath(t *testing.T) {
	// The route the extension registers, and the option that offers it.
	//
	// Both are read from the bundles: the route from the forum one, the
	// option from the admin one.
	routes := registeredRoutePaths(t)
	options := homePageOptionPaths(t)

	assert.Contains(t, routes, "/tags",
		"the extension must register the /tags route")

	assert.Contains(t, options, "/tags",
		"the home-page option must offer the /tags path")

	// And the option's path must BE one of the routes — which is what
	// makes the option work rather than merely appear.
	assert.Contains(t, routes, "/tags",
		"the option's path must name a route the application knows")
}

// registeredRoutePaths returns the paths the bundles register as routes.
//
// It reads the BUILT bundles, because the bundle is what the browser
// loads and the registration is the one thing the build can lose.
func registeredRoutePaths(t *testing.T) []string {
	t.Helper()

	source := readVendoredFrontendFile(t,
		filepath.Join("pb", "flarum", "frontend", "packages", "plugins", "tags", "js", "forum.js"))

	matches := routePathPattern.FindAllStringSubmatch(source, -1)

	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		paths = append(paths, match[1])
	}

	return paths
}

// homePageOptionPaths returns the paths the admin bundle offers as
// home-page options.
func homePageOptionPaths(t *testing.T) []string {
	t.Helper()

	source := readVendoredFrontendFile(t,
		filepath.Join("pb", "flarum", "frontend", "packages", "plugins", "tags", "js", "admin", "addTagsHomePageOption.js"))

	matches := optionPathPattern.FindAllStringSubmatch(source, -1)

	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		paths = append(paths, match[1])
	}

	return paths
}

// routePathPattern matches a route registration in a bundle's source.
//
// The form is `.add('<name>', '<path>', …)` — upstream's `Extend.Routes()`
// spelling, which the extension uses for both `/tags` and `/t/:tags`.
var routePathPattern = regexp.MustCompile(`\.add\('[a-zA-Z]+', '([^']+)'`)

// optionPathPattern matches a home-page option's path.
var optionPathPattern = regexp.MustCompile(`path: '([^']+)'`)

// forumDocumentAttribute reads one attribute of the forum document.
func forumDocumentAttribute(t *testing.T, recorder *httptest.ResponseRecorder, name string) string {
	t.Helper()

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].(map[string]any)
	require.True(t, ok, "the response must carry a data object")

	attributes, ok := data["attributes"].(map[string]any)
	require.True(t, ok, "the document must carry attributes")

	value, isString := attributes[name].(string)
	if !isString {
		return ""
	}

	return value
}
