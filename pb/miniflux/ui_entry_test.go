package miniflux

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The entry page — the whole point of a feed reader.
//
// Every entry list links here, so a broken entry page means a reader can see
// their articles and cannot open one.

// seedEntry stores one entry and returns it.
func seedEntry(t *testing.T, store *Store, feed *model.Feed, hash, title, status string) *model.Entry {
	t.Helper()

	entry := &model.Entry{
		UserID:  feed.UserID,
		FeedID:  feed.ID,
		Title:   title,
		URL:     "https://example.org/" + hash,
		Hash:    hash,
		Status:  status,
		Content: "<p>The body of " + title + ".</p>",
	}
	require.NoError(t, store.CreateEntry(entry))
	return entry
}

// seedEntryAt stores one entry with a specific publication date, for the tests
// that depend on the ORDER of a list.
func seedEntryAt(t *testing.T, store *Store, feed *model.Feed, hash, title string, published time.Time) *model.Entry {
	t.Helper()

	entry := &model.Entry{
		UserID:  feed.UserID,
		FeedID:  feed.ID,
		Title:   title,
		URL:     "https://example.org/" + hash,
		Hash:    hash,
		Status:  model.EntryStatusUnread,
		Content: "<p>The body of " + title + ".</p>",
		Date:    published,
	}
	require.NoError(t, store.CreateEntry(entry))
	return entry
}

// TestEntry_AnArticleOpens is the reported gap: the title in a list must open.
func TestEntry_AnArticleOpens(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-1", "An article", model.EntryStatusUnread)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/unread/entry/"+entry.ID)

	require.Equal(t, http.StatusOK, recorder.Code,
		"the entry page must render, got a redirect to %q", recorder.Header().Get("Location"))
	assert.Contains(t, body, "An article")
	assert.Contains(t, body, "The body of An article",
		"the article body must be rendered, not just the header")
	assert.Contains(t, body, "pagination", "the page carries the prev/next partial")
}

// TestEntry_ThePrevNextStayInTheirScope pins why there is a spelling per list.
//
// The arrows must walk the list the reader was reading: an entry outside the
// scope must never become a neighbour.
func TestEntry_ThePrevNextStayInTheirScope(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	newer := seedEntry(t, store, feed, "hash-newer", "Newer", model.EntryStatusUnread)
	seedEntry(t, store, feed, "hash-older", "Older", model.EntryStatusUnread)
	// A read entry, which must NOT appear as a neighbour of the unread list.
	readEntry := seedEntry(t, store, feed, "hash-read", "Already read", model.EntryStatusRead)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/unread/entry/"+newer.ID)
	require.Equal(t, http.StatusOK, recorder.Code)

	assert.Contains(t, body, "Newer")
	assert.NotContains(t, body, readEntry.ID,
		"an entry outside the scope must not be a neighbour")
}

// TestEntry_EverySpellingRenders pins that no scoped route is a redirect loop.
func TestEntry_EverySpellingRenders(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-loop", "Loop check", model.EntryStatusUnread)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	for _, path := range []string{
		"/flux/unread/entry/" + entry.ID,
		"/flux/history/entry/" + entry.ID,
		"/flux/starred/entry/" + entry.ID,
		"/flux/feed/" + feed.ID + "/entry/" + entry.ID,
		"/flux/category/" + feed.Category.ID + "/entry/" + entry.ID,
		"/flux/entry/" + entry.ID,
	} {
		t.Run(path, func(t *testing.T) {
			body, recorder := signedInGet(t, mux, session, path)
			assert.Equal(t, http.StatusOK, recorder.Code,
				"%s redirected to %q", path, recorder.Header().Get("Location"))
			assert.Contains(t, body, "Loop check")
		})
	}
}

// TestEntry_AnUnknownEntryIs404 pins that a bad id does not 500.
func TestEntry_AnUnknownEntryIs404(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	_, recorder := signedInGet(t, mux, session, "/flux/unread/entry/doesnotexist123")
	assert.Equal(t, http.StatusNotFound, recorder.Code)
}

// TestEntry_TheStarButtonWorks drives the action the page's JS posts.
func TestEntry_TheStarButtonWorks(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-star", "Star me", model.EntryStatusUnread)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	// The action needs a CSRF token, which the page hands out as a COOKIE and
	// echoes in `data-csrf-token`; the page script sends it as a HEADER.
	body, getRecorder := signedInGet(t, mux, session, "/flux/unread/entry/"+entry.ID)
	require.Equal(t, http.StatusOK, getRecorder.Code)

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2, "the entry page must carry a CSRF token for its buttons")
	csrfCookie := cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf")
	require.NotNil(t, csrfCookie)

	request := httptest.NewRequest(http.MethodPost, "/flux/entry/star/"+entry.ID, strings.NewReader(""))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Csrf-Token", match[1])
	request.AddCookie(session)
	request.AddCookie(csrfCookie)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	assert.NotEqual(t, http.StatusForbidden, recorder.Code, "the token in the header must be accepted")

	stored, err := store.EntryByID(user.Id, entry.ID)
	require.NoError(t, err)
	assert.True(t, stored.Starred, "the star must have been applied")
}

// TestEntry_TheStarRefusesWithoutAToken pins the CSRF guard on the actions.
func TestEntry_TheStarRefusesWithoutAToken(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-nocsrf", "No token", model.EntryStatusUnread)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	request := httptest.NewRequest(http.MethodPost, "/flux/entry/star/"+entry.ID, strings.NewReader(""))
	request.AddCookie(session)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	assert.Equal(t, http.StatusForbidden, recorder.Code)

	stored, err := store.EntryByID(user.Id, entry.ID)
	require.NoError(t, err)
	assert.False(t, stored.Starred, "a refused action must change nothing")
}

// TestEntry_ASharedEntryOpensPublicly pins the share round-trip.
//
// The share action is mounted, so it mints codes — and a code that opens nothing
// is a dead end the port created itself. The page is PUBLIC: the reader who was
// sent the link has no account, and the code is the credential.
func TestEntry_ASharedEntryOpensPublicly(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-share", "Shared article", "unread")

	code, _, err := store.EntryShareCode(user.Id, entry.ID)
	require.NoError(t, err)
	require.NotEmpty(t, code)

	mux := mountTestModule(t, app)

	// NO cookie, NO header: exactly how the recipient arrives.
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/share/"+code, nil))

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "Shared article")
}

// TestEntry_AnUnknownShareCodeIs404 pins that a bad code does not 500.
func TestEntry_AnUnknownShareCodeIs404(t *testing.T) {
	app := newTestApp(t)
	newTestUser(t, app, "reader")
	mux := mountTestModule(t, app)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/flux/share/not-a-real-code", nil))

	assert.Equal(t, http.StatusNotFound, recorder.Code)
}

// TestTags_ThePageListsOnlyThatTag pins the tag page AND the anchoring.
//
// Tags live in a JSON array column, so the filter is a LIKE. A bare `%work%`
// matches `"workout"` too, which would quietly show entries about working out on
// the page for `work` — so the pattern includes the quotes and this test seeds
// both tags on purpose.
func TestTags_ThePageListsOnlyThatTag(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	withTag := seedEntry(t, store, feed, "hash-work", "About work", "unread")
	withTag.Tags = []string{"work"}
	require.NoError(t, store.UpdateEntryContent(withTag))

	lookalike := seedEntry(t, store, feed, "hash-workout", "About workout", "unread")
	lookalike.Tags = []string{"workout"}
	require.NoError(t, store.UpdateEntryContent(lookalike))

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/tags/work/entries/all")

	require.Equal(t, http.StatusOK, recorder.Code, body)
	assert.Contains(t, body, "About work")
	assert.NotContains(t, body, "About workout",
		"the tag filter must match the JSON element, not a substring of it")
}

// TestTags_TheEntryOpensInItsTagScope pins the scoped entry spelling.
func TestTags_TheEntryOpensInItsTagScope(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := seedEntry(t, store, feed, "hash-tagentry", "Tagged article", "unread")
	entry.Tags = []string{"work"}
	require.NoError(t, store.UpdateEntryContent(entry))

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/tags/work/entry/"+entry.ID)

	require.Equal(t, http.StatusOK, recorder.Code,
		"redirected to %q", recorder.Header().Get("Location"))
	assert.Contains(t, body, "Tagged article")
}

// TestEntry_TheArrowsSurviveMarkAsReadOnView is the reported bug: with the
// reader's mark-as-read-on-view preference ON, every article opened from the
// unread list lost both arrows.
//
// The cause was an ordering mistake, not a missing feature: the entry was marked
// read FIRST and the neighbours were then looked for in a list filtered to
// UNREAD, so the entry had already removed itself from the list being searched.
func TestEntry_TheArrowsSurviveMarkAsReadOnView(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	// Distinct dates, so the list order is the one this test assumes. Equal dates
	// fall back to the record id, which is random.
	base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	newer := seedEntryAt(t, store, feed, "hash-n", "Newer", base.Add(2*time.Hour))
	middle := seedEntryAt(t, store, feed, "hash-m", "Middle", base.Add(time.Hour))
	older := seedEntryAt(t, store, feed, "hash-o", "Older", base)

	prefs, err := store.UserPreferences(user.Id)
	require.NoError(t, err)
	prefs.MarkReadOnView = true
	require.NoError(t, store.UpdateUserPreferences(prefs))

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, recorder := signedInGet(t, mux, session, "/flux/unread/entry/"+middle.ID)
	require.Equal(t, http.StatusOK, recorder.Code)

	assert.NotContains(t, body, "pagination-prev disabled",
		"marking the entry read must not remove the arrows")
	assert.Contains(t, body, "/unread/entry/"+newer.ID, "the newer neighbour must be offered")
	assert.Contains(t, body, "/unread/entry/"+older.ID, "the older neighbour must be offered")

	// The preference must still be honoured: the arrows must not be kept by
	// quietly ignoring the setting.
	stored, err := store.EntryByID(user.Id, middle.ID)
	require.NoError(t, err)
	assert.Equal(t, model.EntryStatusRead, stored.Status)
}

// TestEntry_ANeighbourIsFoundPastTheOldScanWindow pins that the lookup is
// relative to the entry rather than a scan of the newest page.
//
// The previous implementation listed at most 200 entries and located the entry
// in them, so a reader with a few hundred unread items got no arrows on anything
// older than the newest 200 — with no error to explain why.
func TestEntry_ANeighbourIsFoundPastTheOldScanWindow(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	const total = 205
	seeded := make([]*model.Entry, 0, total)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for index := range total {
		entry := &model.Entry{
			UserID:  user.Id,
			FeedID:  feed.ID,
			Title:   fmt.Sprintf("Article %03d", index),
			URL:     fmt.Sprintf("https://example.org/%03d", index),
			Hash:    fmt.Sprintf("hash-%03d", index),
			Status:  model.EntryStatusUnread,
			Content: "<p>body</p>",
			// Ascending dates, so the LAST row is the newest.
			Date: base.Add(time.Duration(index) * time.Hour),
		}
		require.NoError(t, store.CreateEntry(entry))
		seeded = append(seeded, entry)
	}

	// The oldest article: 204 newer rows sit between it and the top of the list.
	oldest := seeded[0]
	query := model.EntryQuery{Order: "published_at", Direction: "desc", Status: model.EntryStatusUnread}

	prev, next, err := store.EntryNeighbours(user.Id, query, oldest)
	require.NoError(t, err)

	// In a newest-first list "previous" is the NEWER article — the one above it —
	// which is the same pair upstream returns for a `desc` direction.
	require.NotNil(t, prev, "the oldest article must still reach the article above it")
	assert.Equal(t, seeded[1].ID, prev.ID)
	assert.Nil(t, next, "nothing is older than the oldest article")
}

// TestEntry_NeighboursSurviveATiedTimestamp pins the (column, id) cursor.
//
// A feed that publishes a batch stamps every item with the same date, and a
// cursor on the date alone is neither greater nor less than its equal siblings —
// so every member of such a batch would look like it had no neighbours.
func TestEntry_NeighboursSurviveATiedTimestamp(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	stamp := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

	seeded := make(model.Entries, 0, 3)
	for index, title := range []string{"First", "Second", "Third"} {
		entry := &model.Entry{
			UserID:  user.Id,
			FeedID:  feed.ID,
			Title:   title,
			URL:     fmt.Sprintf("https://example.org/tie-%d", index),
			Hash:    fmt.Sprintf("tie-%d", index),
			Status:  model.EntryStatusUnread,
			Content: "<p>body</p>",
			Date:    stamp,
		}
		require.NoError(t, store.CreateEntry(entry))
		seeded = append(seeded, entry)
	}

	// The tie is broken by the record id, so the middle of the list is the middle
	// of the ids — not the middle of the insertion order.
	slices.SortFunc(seeded, func(a, b *model.Entry) int { return strings.Compare(b.ID, a.ID) })
	middle := seeded[1]

	query := model.EntryQuery{Order: "published_at", Direction: "desc", Status: model.EntryStatusUnread}
	prev, next, err := store.EntryNeighbours(user.Id, query, middle)
	require.NoError(t, err)

	assert.NotNil(t, prev, "a tied timestamp must still have a neighbour above it")
	assert.NotNil(t, next, "a tied timestamp must still have a neighbour below it")
	assert.Equal(t, seeded[0].ID, prev.ID, "the neighbour above is the next id up")
	assert.Equal(t, seeded[2].ID, next.ID, "the neighbour below is the next id down")
	assert.NotEqual(t, middle.ID, prev.ID, "the entry is not its own neighbour")
	assert.NotEqual(t, middle.ID, next.ID)
}
