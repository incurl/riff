package miniflux

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Marking an entry read — reported as "entries read not marked accordingly".
//
// # Three faults, all in one button
//
//  1. The script sent the ids as `parseInt(id, 10)`, so a PocketBase record id
//     became NaN -> JSON null, and the server was asked to mark an entry that does
//     not exist.
//  2. The handler read FORM values, so a JSON body left the status empty and it
//     answered 400.
//  3. The handler redirected, while the script reads the response as a bare number
//     (the count of entries that changed) to adjust the unread counter.
//
// So the entry stayed unread and the counter never moved. This test drives the
// script's exact request and asserts the outcome a reader judges it by.

// postEntryStatus posts the toggle-status request the way app.js does.
func postEntryStatus(t *testing.T, mux http.Handler, session, csrfCookie *http.Cookie, csrfToken, body string) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(http.MethodPost, "/flux/entry/status", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Csrf-Token", csrfToken)
	request.AddCookie(session)
	if csrfCookie != nil {
		request.AddCookie(csrfCookie)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

// TestStatus_MarkingReadMovesTheEntryOutOfUnread is the reported bug.
func TestStatus_MarkingReadMovesTheEntryOutOfUnread(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-status", "Read me", model.EntryStatusUnread)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, pageRecorder := signedInGet(t, mux, session, "/flux/unread")
	require.Equal(t, http.StatusOK, pageRecorder.Code)
	require.Contains(t, body, "Read me")

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)
	csrfCookie := cookieNamed(pageRecorder.Result().Cookies(), "miniflux_csrf")

	// The ids are STRINGS: this is the JSON the script sends after the parseInt fix.
	recorder := postEntryStatus(t, mux, session, csrfCookie, match[1],
		`{"entry_ids":["`+entry.ID+`"],"status":"read"}`)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The script reads a NUMBER, not a redirect and not an envelope.
	assert.Equal(t, "1", strings.TrimSpace(recorder.Body.String()),
		"the response must be the count of entries that changed")

	stored, err := store.EntryByID(user.Id, entry.ID)
	require.NoError(t, err)
	assert.Equal(t, model.EntryStatusRead, stored.Status, "the entry must be read in the database")

	// And the list the reader looks at agrees.
	unread, _ := signedInGet(t, mux, session, "/flux/unread")
	assert.NotContains(t, unread, "Read me", "a read entry must leave the unread list")

	history, _ := signedInGet(t, mux, session, "/flux/history")
	assert.Contains(t, history, "Read me", "and appear in the history")
}

// TestStatus_MarkingUnreadPutsItBack pins the other direction, because a toggle
// that only works one way is the kind of half-fix that reads as fixed.
func TestStatus_MarkingUnreadPutsItBack(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-unread-again", "Back to unread", model.EntryStatusRead)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, pageRecorder := signedInGet(t, mux, session, "/flux/history")
	require.Equal(t, http.StatusOK, pageRecorder.Code)
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := postEntryStatus(t, mux, session,
		cookieNamed(pageRecorder.Result().Cookies(), "miniflux_csrf"), match[1],
		`{"entry_ids":["`+entry.ID+`"],"status":"unread"}`)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "1", strings.TrimSpace(recorder.Body.String()))

	stored, err := store.EntryByID(user.Id, entry.ID)
	require.NoError(t, err)
	assert.Equal(t, model.EntryStatusUnread, stored.Status)
}

// TestStatus_AnUnknownIDChangesNothing pins that a bad id is a zero, not a 500 —
// the answer the counter arithmetic depends on.
func TestStatus_AnUnknownIDChangesNothing(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, pageRecorder := signedInGet(t, mux, session, "/flux/unread")
	require.Equal(t, http.StatusOK, pageRecorder.Code)
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := postEntryStatus(t, mux, session,
		cookieNamed(pageRecorder.Result().Cookies(), "miniflux_csrf"), match[1],
		`{"entry_ids":["doesnotexist123"],"status":"read"}`)

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Equal(t, "0", strings.TrimSpace(recorder.Body.String()))
}

// TestStatus_AnInvalidStatusIsRefused pins the guard.
func TestStatus_AnInvalidStatusIsRefused(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := seedEntry(t, store, feed, "hash-bad-status", "Nope", model.EntryStatusUnread)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	body, pageRecorder := signedInGet(t, mux, session, "/flux/unread")
	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2)

	recorder := postEntryStatus(t, mux, session,
		cookieNamed(pageRecorder.Result().Cookies(), "miniflux_csrf"), match[1],
		`{"entry_ids":["`+entry.ID+`"],"status":"archived"}`)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
}
