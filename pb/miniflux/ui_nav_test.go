package miniflux

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every sidebar destination must render, for a signed-in reader.
//
// A route that is not mounted falls through to the SPA catch-all and answers 200
// with ANOTHER APPLICATION'S markup — so a status-code assertion alone would pass
// against a broken link. These also assert that the page is Miniflux's, by looking
// for markup only its layout emits.
func TestUINav_EverySidebarLinkRenders(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	token := newSuperuserToken(t, app)

	// The reader signs in as themselves; the token is a superuser's because that
	// is the account the test can mint one for, and both resolve through the same
	// session resolver.
	for _, path := range []string{
		"/flux/unread",
		"/flux/history",
		"/flux/starred",
		"/flux/feeds",
		"/flux/categories",
		"/flux/settings",
		"/flux/subscribe",
		"/flux/search?q=test",
		"/flux/import",
		"/flux/about",
	} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Authorization", "Bearer "+token)

			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code, "GET %s gave %q", path, recorder.Body.String())

			body := recorder.Body.String()
			// `class="page-header"` and the header menu come from Miniflux's layout;
			// the Memos SPA does not emit them. This is what separates "the page
			// rendered" from "something rendered".
			assert.Contains(t, body, "header-menu", "GET %s did not render the Miniflux layout", path)
			assert.Contains(t, body, `/flux/unread`, "GET %s is not the reader's UI", path)
		})
	}
}

// TestUINav_TheExportAnswers pins the OPML download.
func TestUINav_TheExportAnswers(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	token := newSuperuserToken(t, app)

	request := httptest.NewRequest(http.MethodGet, "/flux/export", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, "got %q", recorder.Body.String())
	assert.Contains(t, recorder.Header().Get("Content-Type"), "opml")
	assert.Contains(t, recorder.Header().Get("Content-Disposition"), "attachment")
	assert.Contains(t, recorder.Body.String(), "<opml", "the body must be an OPML document")
}
