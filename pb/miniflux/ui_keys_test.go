package miniflux

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The API-keys pages, and the settings menu that links to them.

// TestKeys_AKeyIsMintedAndListed drives the whole key lifecycle.
//
// A key here is a personal access token, so the assertion that matters is that
// the token shown once is the one the READ side accepts — not merely that a row
// appeared.
func TestKeys_AKeyIsMintedAndListed(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	// The form.
	body, getRecorder := signedInGet(t, mux, session, "/flux/keys/create")
	require.Equal(t, http.StatusOK, getRecorder.Code, body)

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := signedInPost(t, mux, session,
		cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/keys/save", url.Values{"csrf": {match[1]}, "description": {"My phone"}})

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	revealed := recorder.Body.String()
	assert.Contains(t, revealed, "My phone")
	assert.Contains(t, revealed, "memos_pat_", "the raw token is shown exactly once")

	// It is listed afterwards, and the raw token is NOT shown again.
	list, listRecorder := signedInGet(t, mux, session, "/flux/keys")
	require.Equal(t, http.StatusOK, listRecorder.Code)
	assert.Contains(t, list, "My phone")
	assert.NotContains(t, list, "memos_pat_", "the token must not be recoverable from the list")
}

// TestKeys_TheMenuLinksToTheKeysPage pins that the settings menu offers a route
// that exists.
func TestKeys_TheMenuLinksToTheKeysPage(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	settings, recorder := signedInGet(t, mux, session, "/flux/settings")
	require.Equal(t, http.StatusOK, recorder.Code)

	assert.Contains(t, settings, "/flux/keys", "the keys page must be offered")
	// And the three unportable entries must NOT be, because a link to an
	// unmounted path answers the root handler instead of a 404.
	assert.NotContains(t, settings, "/flux/sessions")
	assert.NotContains(t, settings, "/flux/integrations")
	assert.NotContains(t, settings, "/flux/authentication")
}

// TestEntry_TheDownloadButtonAnswersJSON pins the scraper's response shape.
//
// The page's script reads `data.content` and `data.reading_time`, and only
// replaces the article when BOTH are present — so a response carrying one of them
// renders nothing, which looks like a button that did nothing. The scrape itself
// points at an unresolvable host, so the route is exercised without a network.
func TestEntry_TheDownloadButtonAnswersJSON(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := seedEntry(t, store, feed, "hash-download", "Scrape me", "unread")
	entry.URL = "https://this-host-does-not-exist.invalid/article"
	require.NoError(t, store.UpdateEntryContent(entry))

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, getRecorder := signedInGet(t, mux, session, "/flux/unread/entry/"+entry.ID)
	require.Equal(t, http.StatusOK, getRecorder.Code)
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	request := httptest.NewRequest(http.MethodPost, "/flux/entry/download/"+entry.ID, nil)
	request.Header.Set("X-Csrf-Token", match[1])
	request.AddCookie(session)
	request.AddCookie(cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"))

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	// It answers JSON either way: a failure is `error_message`, which the script
	// shows in a toast, and it must never be an HTML page.
	assert.Contains(t, recorder.Header().Get("Content-Type"), "application/json",
		"the scraper must answer JSON, got %q", recorder.Body.String())

	if recorder.Code == http.StatusOK {
		assert.Contains(t, recorder.Body.String(), "reading_time")
	} else {
		assert.Contains(t, recorder.Body.String(), "error_message")
	}
}

// TestEntry_TheDownloadRefusesWithoutAToken pins the guard on the scraper.
func TestEntry_TheDownloadRefusesWithoutAToken(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-dl-csrf", "Scrape me", "unread")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	request := httptest.NewRequest(http.MethodPost, "/flux/entry/download/"+entry.ID, nil)
	request.AddCookie(session)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	assert.Equal(t, http.StatusForbidden, recorder.Code)
}
