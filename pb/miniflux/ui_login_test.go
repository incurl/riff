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

// The sign-in flow, end to end, over a BROWSER's credentials.
//
// # Why this test did not exist, and why it matters
//
// Every other test in this package authenticates with an `Authorization` header,
// which is what the REST API and a curl user send. A browser cannot send that
// header on a navigation. Sign-in was therefore broken in a way no test could
// see: the module minted a valid session and wrote it to a cookie, and PocketBase
// v0.40's auth middleware reads the header only — so every page load arrived with
// no credential and bounced back to the login page.
//
// So the assertions here are deliberately about the COOKIE and about a request
// that carries NO header at all.

// csrfFieldPattern finds the hidden CSRF input the login form renders.
var csrfFieldPattern = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// cookieNamed returns a cookie from a response, or nil.
func cookieNamed(cookies []*http.Cookie, name string) *http.Cookie {
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

// loginForm loads the login page and returns its CSRF token and cookie.
func loginForm(t *testing.T, mux http.Handler) (string, *http.Cookie) {
	t.Helper()

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/login", nil))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	match := csrfFieldPattern.FindStringSubmatch(recorder.Body.String())
	require.Len(t, match, 2, "the login form must carry a CSRF token")

	cookie := cookieNamed(recorder.Result().Cookies(), "miniflux_csrf")
	require.NotNil(t, cookie, "the GET must set the CSRF cookie the POST is checked against")

	return match[1], cookie
}

// submitLogin posts the form the way a browser would.
func submitLogin(t *testing.T, mux http.Handler, csrf string, csrfCookie *http.Cookie, password string) *httptest.ResponseRecorder {
	t.Helper()

	body := url.Values{
		"csrf":         {csrf},
		"redirect_url": {""},
		"username":     {"reader"},
		"password":     {password},
	}

	request := httptest.NewRequest(http.MethodPost, "/flux/login", strings.NewReader(body.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

// TestLogin_TheSessionCookieSignsTheReaderIn walks the whole flow:
// load the form, post it, then request a page the way a browser would.
func TestLogin_TheSessionCookieSignsTheReaderIn(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)

	// 1. The form, and the double-submit token it hands out.
	csrf, csrfCookie := loginForm(t, mux)

	// 2. The POST, with the cookie the browser would send.
	submitted := submitLogin(t, mux, csrf, csrfCookie, "a-very-long-password-1")

	require.Equal(t, http.StatusFound, submitted.Code,
		"a valid sign-in must redirect, got %q", submitted.Body.String())
	assert.Equal(t, "/flux/unread", submitted.Header().Get("Location"))

	session := cookieNamed(submitted.Result().Cookies(), "miniflux_session")
	require.NotNil(t, session, "sign-in must set the session cookie")
	require.NotEmpty(t, session.Value)

	// The cookie must be scoped to the module, and must not be readable by script.
	assert.Equal(t, "/flux/", session.Path)
	assert.True(t, session.HttpOnly)

	// 3. THE REGRESSION: a page load carrying the cookie and NO Authorization
	// header. Before the fix this redirected to /flux/login, which is exactly what
	// "login does not work" looked like.
	page := httptest.NewRequest(http.MethodGet, "/flux/unread", nil)
	page.AddCookie(session)

	loaded := httptest.NewRecorder()
	mux.ServeHTTP(loaded, page)

	require.Equal(t, http.StatusOK, loaded.Code,
		"a signed-in browser must not be bounced back to the login page (got %d, Location %q)",
		loaded.Code, loaded.Header().Get("Location"))

	rendered := loaded.Body.String()
	assert.Contains(t, rendered, "header-menu", "the reader's layout must render")
	assert.NotContains(t, rendered, "login-form", "the reader must not be shown the login form")
}

// TestLogin_AWrongPasswordIsRefusedAndSaysSo pins the failure path, because a
// login that "does not work" for a RIGHT password must not be fixed by making a
// WRONG one succeed.
func TestLogin_AWrongPasswordIsRefusedAndSaysSo(t *testing.T) {
	app := newTestApp(t)
	newTestUser(t, app, "reader")
	mux := mountTestModule(t, app)

	csrf, csrfCookie := loginForm(t, mux)
	submitted := submitLogin(t, mux, csrf, csrfCookie, "wrong-password-entirely")

	// Re-rendered with a message, not redirected, and no session minted.
	assert.Equal(t, http.StatusOK, submitted.Code)
	assert.Contains(t, submitted.Body.String(), "Invalid username or password.")
	assert.Nil(t, cookieNamed(submitted.Result().Cookies(), "miniflux_session"),
		"a failed sign-in must not mint a session")
}

// TestLogin_AnExpiredOrForgedCookieIsAnonymous pins that a bad cookie is simply
// not a credential, rather than an error page.
func TestLogin_AnExpiredOrForgedCookieIsAnonymous(t *testing.T) {
	app := newTestApp(t)
	newTestUser(t, app, "reader")
	mux := mountTestModule(t, app)

	page := httptest.NewRequest(http.MethodGet, "/flux/unread", nil)
	page.AddCookie(&http.Cookie{Name: "miniflux_session", Value: "not-a-real-token"})

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, page)

	assert.Equal(t, http.StatusFound, recorder.Code, "a forged cookie must not authorise the request")
	assert.Contains(t, recorder.Header().Get("Location"), "/flux/login")
}

// TestLogout_ClearsTheCookieAtThePathItWasSetWith pins a trap the fix created:
// a cookie is identified by NAME AND PATH, so clearing it at a different path
// leaves the real one in place and the reader stays signed in.
func TestLogout_ClearsTheCookieAtThePathItWasSetWith(t *testing.T) {
	app := newTestApp(t)
	newTestUser(t, app, "reader")
	mux := mountTestModule(t, app)

	csrf, csrfCookie := loginForm(t, mux)
	submitted := submitLogin(t, mux, csrf, csrfCookie, "a-very-long-password-1")
	session := cookieNamed(submitted.Result().Cookies(), "miniflux_session")
	require.NotNil(t, session)

	request := httptest.NewRequest(http.MethodPost, "/flux/logout", nil)
	request.AddCookie(session)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusFound, recorder.Code)

	cleared := cookieNamed(recorder.Result().Cookies(), "miniflux_session")
	require.NotNil(t, cleared, "logout must clear the session cookie")

	assert.Equal(t, session.Path, cleared.Path,
		"the clearing cookie must carry the SAME path, or the browser keeps the real one")
	assert.Empty(t, cleared.Value)
	assert.Negative(t, cleared.MaxAge, "a negative MaxAge is what expires it")
}

// TestCSRF_OneCookieAndTheFormMatchesIt pins the invariant that a double submit
// depends on, and that two separate bugs each broke.
//
// A response may carry `miniflux_csrf` more than once (one page minting its own
// token on top of newView's), and a browser keeps the LAST. Meanwhile the form
// echoes whichever token the handler chose. If those two disagree the reader can
// never pass the check — and an httptest-based suite will not notice, because
// `Result().Cookies()` hands back the FIRST.
//
// So this asserts on the LAST cookie, which is the one a browser keeps.
func TestCSRF_OneCookieAndTheFormMatchesIt(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)

	for _, path := range []string{"/flux/login", "/flux/category/create"} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			if path != "/flux/login" {
				request.AddCookie(signIn(t, mux))
			}

			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

			var csrfCookies []string
			for _, cookie := range recorder.Result().Cookies() {
				if cookie.Name == "miniflux_csrf" {
					csrfCookies = append(csrfCookies, cookie.Value)
				}
			}

			require.NotEmpty(t, csrfCookies, "the page must hand the browser a CSRF cookie")
			assert.Len(t, csrfCookies, 1,
				"one page must set the cookie ONCE; a second Set-Cookie means the browser and the form disagree")

			match := csrfInputPattern.FindStringSubmatch(recorder.Body.String())
			if len(match) == 2 {
				// The browser keeps the last one. The form must echo that one.
				assert.Equal(t, csrfCookies[len(csrfCookies)-1], match[1],
					"the form's token must be the cookie the browser keeps")
			}
		})
	}
}
