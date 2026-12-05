package miniflux

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Adding a subscription, through the form a browser submits.
//
// # The reported bug
//
// Every submit answered `{"message":"A feed URL and a category are required."}`.
// The template's category field is `category_id` and the handler read `category`,
// so the category was ALWAYS empty and the guard fired on every submit — the form
// was never even looked at.

// submitSubscription posts the add-a-feed form.
func submitSubscription(t *testing.T, mux http.Handler, session *http.Cookie, form url.Values) *httptest.ResponseRecorder {
	t.Helper()

	body, getRecorder := signedInGet(t, mux, session, "/flux/subscribe")
	require.Equal(t, http.StatusOK, getRecorder.Code, body)

	match := csrfInputPattern.FindStringSubmatch(body)
	require.Len(t, match, 2, "the subscribe form must carry a CSRF token")
	form.Set("csrf", match[1])

	return signedInPost(t, mux, session,
		cookieNamed(getRecorder.Result().Cookies(), "miniflux_csrf"),
		"/flux/subscribe", form)
}

// TestSubscribe_TheCategoryFieldIsActuallyRead is the regression.
//
// The URL points at a host that cannot resolve, so the request fails at the FETCH.
// That is the assertion: the form got past its own validation, which it never used
// to, because the category was found.
func TestSubscribe_TheCategoryFieldIsActuallyRead(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	category := testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	recorder := submitSubscription(t, mux, session, url.Values{
		"url":         {"https://this-host-does-not-exist.invalid/feed.xml"},
		"category_id": {category.ID},
	})

	// Re-rendered with a message rather than redirected: the feed was never created.
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	rendered := recorder.Body.String()
	assert.NotContains(t, rendered, "A category is required.",
		"the category field is `category_id`; reading `category` made it look empty")
	assert.Contains(t, rendered, "alert-error",
		"the failure must be reported on the form")

	// And nothing was stored: a URL that does not resolve is not a subscription.
	feeds, err := store.Feeds(user.Id)
	require.NoError(t, err)
	assert.Empty(t, feeds, "a failed fetch must not leave a feed behind")
}

// TestSubscribe_AMissingCategoryIsReported pins the guard that DOES belong.
func TestSubscribe_AMissingCategoryIsReported(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	recorder := submitSubscription(t, mux, session, url.Values{
		"url": {"https://example.org/feed.xml"},
	})

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "category is required")
}

// TestSubscribe_ALoopbackFeedIsRefusedByTheGuard pins that the create path obeys
// the same SSRF policy as a refresh.
//
// The subscription form is the most attacker-shaped input the module has: the
// reader types a URL and the server fetches it. A version that inserted the row
// without fetching would pass every other test here and turn the instance into a
// probe for its own private network.
func TestSubscribe_ALoopbackFeedIsRefusedByTheGuard(t *testing.T) {
	var reached bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte("<rss version=\"2.0\"><channel><title>x</title></channel></rss>"))
	}))
	defer server.Close()

	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	category := testCategory(t, store, user.Id)

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	recorder := submitSubscription(t, mux, session, url.Values{
		"url":         {server.URL + "/feed.xml"},
		"category_id": {category.ID},
	})

	require.Equal(t, http.StatusOK, recorder.Code)
	assert.False(t, reached, "the request must never leave the process")

	assert.Contains(t, strings.ToLower(recorder.Body.String()), "private",
		"the refusal must name the guard, so a timeout cannot be mistaken for it")

	feeds, err := store.Feeds(user.Id)
	require.NoError(t, err)
	assert.Empty(t, feeds)
}
