package miniflux

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Creating, renaming and removing a category, the way a browser does it.
//
// # The reported bug
//
// `/flux/categories` has an "Add category" button pointing at
// `/flux/category/create`, which was never mounted — and an unmounted path under
// `/flux/` answers the module's root handler rather than a 404, so the click put
// the reader back on their unread list and the button looked dead.
//
// These tests therefore go through the HTML form: a hand-built POST would pass
// against a page that renders no form at all.

var csrfInputPattern = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// signIn runs the login flow and returns the session cookie.
func signIn(t *testing.T, mux http.Handler) *http.Cookie {
	t.Helper()

	csrf, csrfCookie := loginForm(t, mux)
	submitted := submitLogin(t, mux, csrf, csrfCookie, "a-very-long-password-1")

	session := cookieNamed(submitted.Result().Cookies(), "miniflux_session")
	require.NotNil(t, session)
	return session
}

// signedInGet opens a page the way a browser would: cookie, no header.
func signedInGet(t *testing.T, mux http.Handler, session *http.Cookie, path string) (string, *httptest.ResponseRecorder) {
	t.Helper()

	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.AddCookie(session)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder.Body.String(), recorder
}

// signedInPost submits a form the way a browser would.
func signedInPost(t *testing.T, mux http.Handler, session, csrfCookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(session)
	if csrfCookie != nil {
		request.AddCookie(csrfCookie)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

// TestCategory_TheCreatePageRenders pins that the button's destination exists.
func TestCategory_TheCreatePageRenders(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/category/create")

	require.Equal(t, http.StatusOK, recorder.Code, body)
	assert.Contains(t, body, "form-title", "the create form must render")
	assert.Contains(t, body, `action="/flux/category/save"`)
	assert.Regexp(t, csrfInputPattern, body)
}

// TestCategory_ACategoryIsCreated is the reported bug, end to end.
func TestCategory_ACategoryIsCreated(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	// The form, and the CSRF cookie the POST is checked against.
	body, getRecorder := signedInGet(t, mux, session, "/flux/category/create")
	require.Equal(t, http.StatusOK, getRecorder.Code, body)

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	csrfCookie := cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf")
	require.NotNil(t, csrfCookie, "the page must hand the browser a CSRF cookie")

	recorder := signedInPost(t, mux, session, csrfCookie, "/flux/category/save", url.Values{
		"csrf":  {match[1]},
		"title": {"Podcasts"},
	})

	require.Equal(t, http.StatusFound, recorder.Code, "the create must redirect, got %q", recorder.Body.String())
	assert.Equal(t, "/flux/categories", recorder.Header().Get("Location"))

	// It is really there, and the list shows it.
	created, err := store.CategoryByTitle(user.Id, "Podcasts")
	require.NoError(t, err, "the category must have been stored")
	assert.Equal(t, "Podcasts", created.Title)

	list, listRecorder := signedInGet(t, mux, session, "/flux/categories")
	require.Equal(t, http.StatusOK, listRecorder.Code)
	assert.Contains(t, list, "Podcasts")
}

// TestCategory_AnEmptyTitleIsRefused pins that the form holds its ground.
func TestCategory_AnEmptyTitleIsRefused(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, getRecorder := signedInGet(t, mux, session, "/flux/category/create")
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := signedInPost(t, mux, session, cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/category/save", url.Values{"csrf": {match[1]}, "title": {"   "}})

	// Re-rendered with a message, not redirected: the reader is on a form.
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "required")
}

// TestCategory_TheLinksAreRealURLs pins the routePath fix.
//
// Upstream's templates spell record ids `%d`; this port's ids are strings, so a
// raw Sprintf rendered `/flux/category/%!d(string=abc)/entries` — a broken link
// on every page, with the page itself rendering perfectly.
func TestCategory_TheLinksAreRealURLs(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/categories")
	require.Equal(t, http.StatusOK, recorder.Code)

	assert.NotContains(t, body, "%!d", "a category id must format into a real URL")
	assert.NotContains(t, body, "%!s", "a category id must format into a real URL")
}

// TestUINav_TheInPageLinksRender walks the links that live INSIDE the pages.
//
// The sidebar test only ever covered the navigation. Every one of these was
// reachable from a page that rendered, and every one of them was unmounted — so
// the click landed on the module's root handler instead of a 404 and the control
// looked dead.
func TestUINav_TheInPageLinksRender(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	category := testCategory(t, store, user.Id)
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	paths := []string{
		"/flux/category/create",
		"/flux/category/" + category.ID + "/edit",
		"/flux/category/" + category.ID + "/entries",
		"/flux/category/" + category.ID + "/feeds",
		"/flux/feed/" + feed.ID + "/edit",
		"/flux/feed/" + feed.ID + "/entries",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			body, recorder := signedInGet(t, mux, session, path)

			require.Equal(t, http.StatusOK, recorder.Code,
				"%s answered %d, Location %q", path, recorder.Code, recorder.Header().Get("Location"))
			assert.Contains(t, body, "header-menu", "%s must render the reader's layout", path)
		})
	}
}
