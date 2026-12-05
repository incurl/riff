package miniflux

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The feed pages: the settings form, the article list, and delete.

// TestFeed_TheEditPageRenders pins the settings link.
func TestFeed_TheEditPageRenders(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/feed/"+feed.ID+"/edit")

	require.Equal(t, http.StatusOK, recorder.Code, body)
	assert.Contains(t, body, "form-title")
	assert.Contains(t, body, `action="/flux/feed/`+feed.ID+`/update"`)
}

// TestFeed_ASettingIsSaved drives the form.
func TestFeed_ASettingIsSaved(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, getRecorder := signedInGet(t, mux, session, "/flux/feed/"+feed.ID+"/edit")
	require.Equal(t, http.StatusOK, getRecorder.Code)

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := signedInPost(t, mux, session,
		cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/feed/"+feed.ID+"/update",
		url.Values{
			"csrf":     {match[1]},
			"title":    {"A renamed feed"},
			"site_url": {"https://example.org"},
			"disabled": {"1"},
		})

	require.Equal(t, http.StatusFound, recorder.Code, recorder.Body.String())
	assert.Equal(t, "/flux/feeds", recorder.Header().Get("Location"))

	stored, err := store.FeedByID(user.Id, feed.ID)
	require.NoError(t, err)
	assert.Equal(t, "A renamed feed", stored.Title)
	assert.True(t, stored.Disabled, "the checkbox must have been read")
}

// TestFeed_ABlankTitleIsRefused pins that the form holds its ground rather than
// storing a nameless row.
func TestFeed_ABlankTitleIsRefused(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, getRecorder := signedInGet(t, mux, session, "/flux/feed/"+feed.ID+"/edit")
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := signedInPost(t, mux, session,
		cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/feed/"+feed.ID+"/update",
		url.Values{"csrf": {match[1]}, "title": {"  "}})

	assert.Equal(t, http.StatusOK, recorder.Code, "a refused save re-renders the form")
	assert.Contains(t, recorder.Body.String(), "required")

	stored, err := store.FeedByID(user.Id, feed.ID)
	require.NoError(t, err)
	assert.Equal(t, "A feed", stored.Title, "the stored title must be untouched")
}

// TestFeed_TheEntriesPageRenders pins the feed's own article list.
func TestFeed_TheEntriesPageRenders(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	seedEntry(t, store, feed, "hash-feed-list", "From the feed", "unread")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/feed/"+feed.ID+"/entries")

	require.Equal(t, http.StatusOK, recorder.Code, body)
	assert.Contains(t, body, "From the feed")
}

// TestFeed_TheRemoveWorks drives the delete button.
func TestFeed_TheRemoveWorks(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	kept := newTestFeed(t, store, user.Id, "https://example.org/other.xml")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, getRecorder := signedInGet(t, mux, session, "/flux/feeds")
	require.Equal(t, http.StatusOK, getRecorder.Code)
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2, "the feed list must carry a CSRF token")

	recorder := signedInPost(t, mux, session,
		cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/feed/"+feed.ID+"/remove", url.Values{"csrf": {match[1]}})

	assert.Equal(t, http.StatusFound, recorder.Code)

	remaining, err := store.Feeds(user.Id)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, kept.ID, remaining[0].ID)
}
