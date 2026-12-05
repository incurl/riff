package miniflux

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Saving the reader's settings — reported as "settings do not persist (themes
// specifically)".
//
// The settings page rendered a form that posted to `/settings`, and only
// `GET /settings` was mounted. So the submit fell through to the module's root
// handler, answered a 302, and every preference reverted on the next page load.
// Nothing errored: the reader saw the page again with their old theme, which is
// why it read as a persistence problem rather than as a missing route.

// submitSettings posts the settings form.
func submitSettings(t *testing.T, mux http.Handler, session *http.Cookie, form url.Values) *httptest.ResponseRecorder {
	t.Helper()

	body, getRecorder := signedInGet(t, mux, session, "/flux/settings")
	require.Equal(t, http.StatusOK, getRecorder.Code, body)

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2, "the settings form must carry a CSRF token")
	form.Set("csrf", match[1])

	return signedInPost(t, mux, session,
		cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/settings", form)
}

// TestSettings_TheThemeIsSaved is the reported bug.
func TestSettings_TheThemeIsSaved(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	recorder := submitSettings(t, mux, session, url.Values{
		"theme":            {"dark_serif"},
		"language":         {"en_US"},
		"timezone":         {"Europe/Paris"},
		"entry_order":      {"published_at"},
		"entry_direction":  {"desc"},
		"entries_per_page": {"42"},
		"display_mode":     {"standalone"},
		"gesture_nav":      {"none"},
	})

	require.Equal(t, http.StatusFound, recorder.Code, recorder.Body.String())
	assert.Equal(t, "/flux/settings", recorder.Header().Get("Location"))

	// The DATABASE is the assertion: a redirect alone does not prove a save.
	stored, err := store.UserPreferences(user.Id)
	require.NoError(t, err)
	require.NotNil(t, stored)

	assert.Equal(t, "dark_serif", stored.Theme)
	assert.Equal(t, "Europe/Paris", stored.Timezone)
	assert.Equal(t, 42, stored.EntriesPerPage)
}

// TestSettings_TheSavedThemeIsUsedOnTheNextPage proves the value is not only
// stored but READ, which is what a reader actually judges this by.
func TestSettings_TheSavedThemeIsUsedOnTheNextPage(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	submitSettings(t, mux, session, url.Values{
		"theme":           {"dark_serif"},
		"entry_direction": {"desc"},
	})

	body, recorder := signedInGet(t, mux, session, "/flux/unread")
	require.Equal(t, http.StatusOK, recorder.Code)

	// The layout picks its stylesheet from the theme, so the theme is visible in
	// the markup the reader is served.
	assert.Contains(t, body, "dark_serif", "the saved theme must be the one the page renders with")
}

// TestSettings_TheReadBehaviorRoundTrips pins the four-state radio, which is
// TWO booleans and therefore easy to map wrongly.
func TestSettings_TheReadBehaviorRoundTrips(t *testing.T) {
	cases := []struct {
		value                      string
		onView, onPlayerCompletion bool
	}{
		{"no_auto_mark_as_read", false, false},
		{"mark_as_read_on_view", true, false},
		{"mark_as_read_on_view_but_wait_for_player_completion", true, true},
		{"mark_as_read_only_on_player_completion", false, true},
	}

	for _, testCase := range cases {
		t.Run(testCase.value, func(t *testing.T) {
			app := newTestApp(t)
			store := NewStore(app)
			user := newTestUser(t, app, "reader")
			testCategory(t, store, user.Id)

			mux := mountTestModule(t, app)
			session := signIn(t, mux)

			submitSettings(t, mux, session, url.Values{"mark_read_behavior": {testCase.value}})

			stored, err := store.UserPreferences(user.Id)
			require.NoError(t, err)
			require.NotNil(t, stored)

			assert.Equal(t, testCase.onView, stored.MarkReadOnView, testCase.value)
			assert.Equal(t, testCase.onPlayerCompletion, stored.MarkReadOnMediaPlayerCompletion, testCase.value)
		})
	}
}
