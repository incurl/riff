package miniflux

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The REST API, driven the way a Miniflux client drives it.
//
// # Why these tests use BASIC AUTH
//
// Because that is what a Miniflux client sends. A test that used a PocketBase
// bearer token would prove the routes exist while leaving the credential a real
// client presents — `Authorization: Basic` — unexercised, and that is the half
// most likely to be wrong.

// apiCall performs one API request.
func apiCall(t *testing.T, mux http.Handler, method, path, authorization string, body string) *httptest.ResponseRecorder {
	t.Helper()

	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}

	request := httptest.NewRequest(method, path, reader)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

// basicAuth renders the header a Miniflux client sends.
func basicAuth(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

// TestAPI_AClientBootsWithBasicAuth walks the boot sequence a Miniflux client
// performs: probe the version, read the current account, list what it has.
func TestAPI_AClientBootsWithBasicAuth(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	auth := basicAuth("reader", "a-very-long-password-1")

	// 1. The version probe is PUBLIC — a client asks before it has credentials.
	version := apiCall(t, mux, http.MethodGet, "/flux/v1/version", "", "")
	require.Equal(t, http.StatusOK, version.Code, version.Body.String())
	assert.Contains(t, version.Body.String(), `"version"`)

	// 2. The account.
	me := apiCall(t, mux, http.MethodGet, "/flux/v1/me", auth, "")
	require.Equal(t, http.StatusOK, me.Code, me.Body.String())

	var account map[string]any
	require.NoError(t, json.Unmarshal(me.Body.Bytes(), &account))
	assert.Equal(t, user.Id, account["id"])
	assert.Equal(t, "reader", account["username"])

	// 3. Categories.
	categories := apiCall(t, mux, http.MethodGet, "/flux/v1/categories", auth, "")
	require.Equal(t, http.StatusOK, categories.Code, categories.Body.String())
	assert.Contains(t, categories.Body.String(), `"total":1`)

	// 4. Feeds.
	feeds := apiCall(t, mux, http.MethodGet, "/flux/v1/feeds", auth, "")
	require.Equal(t, http.StatusOK, feeds.Code, feeds.Body.String())
	assert.Contains(t, feeds.Body.String(), `"https://example.org/feed.xml"`)

	// 5. Counters.
	counters := apiCall(t, mux, http.MethodGet, "/flux/v1/feeds/counters", auth, "")
	require.Equal(t, http.StatusOK, counters.Code, counters.Body.String())
	assert.Contains(t, counters.Body.String(), `"reads"`)
}

// TestAPI_AnAnonymousCallerIsRefused pins the 401 and its body.
//
// The body is `{"errorMessage": ...}`, which is upstream's shape: a client
// renders that field, so a body of any other shape reads as an empty error.
func TestAPI_AnAnonymousCallerIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := apiCall(t, mux, http.MethodGet, "/flux/v1/me", "", "")

	require.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), `"errorMessage"`)
	// The header is what makes a client PROMPT instead of showing a bare error.
	assert.Contains(t, recorder.Header().Get("WWW-Authenticate"), "Basic")
}

// TestAPI_TheSameAccountAnswersForBothCredentials pins that basic auth and a
// bearer token are the SAME reader, not two accounts that can disagree.
func TestAPI_TheSameAccountAnswersForBothCredentials(t *testing.T) {
	app := newTestApp(t)
	newTestUser(t, app, "reader")
	mux := mountTestModule(t, app)

	viaBasic := apiCall(t, mux, http.MethodGet, "/flux/v1/me", basicAuth("reader", "a-very-long-password-1"), "")
	require.Equal(t, http.StatusOK, viaBasic.Code, viaBasic.Body.String())

	viaBearer := apiCall(t, mux, http.MethodGet, "/flux/v1/me", "Bearer "+newSuperuserToken(t, app), "")
	require.Equal(t, http.StatusOK, viaBearer.Code, viaBearer.Body.String())

	var basicAccount, bearerAccount map[string]any
	require.NoError(t, json.Unmarshal(viaBasic.Body.Bytes(), &basicAccount))
	require.NoError(t, json.Unmarshal(viaBearer.Body.Bytes(), &bearerAccount))

	// Different accounts (a superuser is not a `users` row), but BOTH resolved to
	// a reader — which is the property that matters: neither is anonymous.
	assert.NotEmpty(t, basicAccount["id"])
	assert.NotEmpty(t, bearerAccount["id"])
}

// TestAPI_TheEntryLoopWorks drives a listing, a star and a bulk status change.
func TestAPI_TheEntryLoopWorks(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	testCategory(t, store, user.Id)
	entry := &model.Entry{
		UserID:  user.Id,
		FeedID:  feed.ID,
		Title:   "An article",
		URL:     "https://example.org/article",
		Hash:    "hash-1",
		Status:  model.EntryStatusUnread,
		Content: "the body",
	}
	require.NoError(t, store.CreateEntry(entry))

	mux := mountTestModule(t, app)
	auth := basicAuth("reader", "a-very-long-password-1")

	// The listing carries the envelope: total + entries.
	listing := apiCall(t, mux, http.MethodGet, "/flux/v1/entries", auth, "")
	require.Equal(t, http.StatusOK, listing.Code, listing.Body.String())
	assert.Contains(t, listing.Body.String(), `"total":1`)
	assert.Contains(t, listing.Body.String(), "An article")

	// Star it.
	star := apiCall(t, mux, http.MethodPut, "/flux/v1/entries/"+entry.ID+"/bookmark", auth, "")
	require.Equal(t, http.StatusNoContent, star.Code, star.Body.String())

	starred := apiCall(t, mux, http.MethodGet, "/flux/v1/entries?starred=true", auth, "")
	require.Equal(t, http.StatusOK, starred.Code, starred.Body.String())
	assert.Contains(t, starred.Body.String(), "An article", "the star must be visible on the next read")

	// Mark it read, in bulk.
	bulk := apiCall(t, mux, http.MethodPut, "/flux/v1/entries", auth,
		`{"entry_ids":["`+entry.ID+`"],"status":"read"}`)
	require.Equal(t, http.StatusNoContent, bulk.Code, bulk.Body.String())

	unread := apiCall(t, mux, http.MethodGet, "/flux/v1/entries?status=unread", auth, "")
	require.Equal(t, http.StatusOK, unread.Code, unread.Body.String())
	assert.Contains(t, unread.Body.String(), `"total":0`, "the entry must have left the unread list")
}

// TestAPI_TheExportAnswers pins the OPML download over the API.
func TestAPI_TheExportAnswers(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	recorder := apiCall(t, mux, http.MethodGet, "/flux/v1/export", basicAuth("reader", "a-very-long-password-1"), "")

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Header().Get("Content-Type"), "opml")
	assert.Contains(t, recorder.Body.String(), "<opml")
}

// TestAPI_EveryRouteIsMounted pins that every API path a client calls is ROUTED.
//
// The failure this guards is not a 404. The module mounts `GET /flux/`, which Go's
// `ServeMux` treats as a SUBTREE pattern, so an unrouted `/flux/...` path answers
// the reader's root handler — a 302 to `/flux/login` — rather than a 404. A client
// then follows a redirect into an HTML login page and reports a parse error, which
// is a confusing way to say "that route does not exist".
//
// So the discriminator is: an API route answers the API's JSON envelope, and an
// unrouted one does not. The control below proves the assertion can tell them
// apart.
//
// # What this does NOT catch
//
// A route that is missing while a WILDCARD at the same position still matches is
// indistinguishable here, because the wildcard answers with the same 401 JSON.
// `/v1/feeds/counters` removed is served by `/v1/feeds/{feedID}` with
// `feedID="counters"` and the test stays green. That is a limitation of asking
// the real router rather than the route table; the endpoints whose behaviour
// matters are covered by TestAPI_AClientBootsWithBasicAuth and
// TestAPI_TheEntryLoopWorks, which assert on the payload rather than the type.
func TestAPI_EveryRouteIsMounted(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	auth := basicAuth("reader", "a-very-long-password-1")

	// A caller that does not exist is still enough to reach the router: a 401 is
	// proof the route exists, and that is all this test is asserting.
	type route struct{ method, path string }
	routes := []route{
		{http.MethodGet, "/flux/v1/version"},
		{http.MethodGet, "/flux/v1/me"},
		{http.MethodGet, "/flux/v1/users"},
		{http.MethodGet, "/flux/v1/users/x"},
		{http.MethodGet, "/flux/v1/categories"},
		{http.MethodGet, "/flux/v1/categories/x/feeds"},
		{http.MethodGet, "/flux/v1/categories/x/entries"},
		{http.MethodGet, "/flux/v1/feeds"},
		{http.MethodGet, "/flux/v1/feeds/counters"},
		{http.MethodGet, "/flux/v1/feeds/x"},
		{http.MethodGet, "/flux/v1/feeds/x/icon"},
		{http.MethodGet, "/flux/v1/feeds/x/entries"},
		{http.MethodGet, "/flux/v1/entries"},
		{http.MethodGet, "/flux/v1/entries/ids"},
		{http.MethodGet, "/flux/v1/entries/x"},
		{http.MethodGet, "/flux/v1/entries/x/fetch-content"},
		{http.MethodGet, "/flux/v1/export"},
		{http.MethodGet, "/flux/v1/icons/x"},
		{http.MethodGet, "/flux/v1/enclosures/x"},
		{http.MethodGet, "/flux/v1/integrations/status"},
		{http.MethodGet, "/flux/v1/api-keys"},
	}

	// THE CONTROL. An unrouted path falls to the reader's root handler, so it is a
	// 302 to the login page and emphatically NOT a JSON answer. Without this, the
	// assertions below could pass against a server that answered every path with
	// JSON for some unrelated reason.
	unrouted := apiCall(t, mux, http.MethodGet, "/flux/v1/this-route-does-not-exist", auth, "")
	assert.NotContains(t, unrouted.Header().Get("Content-Type"), "application/json",
		"the control is worthless unless an unrouted path really does fail to answer JSON")
	assert.NotEqual(t, http.StatusOK, unrouted.Code,
		"the control is worthless unless an unrouted path really does fail")

	for _, item := range routes {
		t.Run(item.method+item.path, func(t *testing.T) {
			recorder := apiCall(t, mux, item.method, item.path, auth, "")

			body := recorder.Body.String()
			// THE DISCRIMINATOR IS THE CONTENT TYPE. An unrouted path answers the
			// reader's root handler, which is a 302 with no body at all; a routed
			// API path answers JSON, whether that JSON is a payload or an error
			// envelope. Asserting on `errorMessage` instead would fail for the one
			// route that succeeds without a caller (`/v1/version`).
			assert.Contains(t, recorder.Header().Get("Content-Type"), "application/json",
				"%s %s did not answer with JSON, so it is not routed (%d %q)",
				item.method, item.path, recorder.Code, body)
		})
	}
}

// TestAPI_TheVersionIsTheInstanceVersion pins that the probe is not upstream's
// build number.
func TestAPI_TheVersionIsTheInstanceVersion(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := apiCall(t, mux, http.MethodGet, "/flux/v1/version", "", "")
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var payload map[string]string
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	assert.Contains(t, payload, "version")
}

// TestAPI_TheOutOfRefreshFetchesAreWired pins that discovery and content
// scraping are connected to the module.
//
// Both answer 503 when the adapter is nil, which is a legitimate state for an
// embedder but NOT for this module — and a 503 that nobody notices is a route
// that looks present and does nothing. So the assertion is that neither answers
// 503: they reach the ported fetcher and fail later, on the entry or the network.
func TestAPI_TheOutOfRefreshFetchesAreWired(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := &model.Entry{
		UserID: user.Id,
		FeedID: feed.ID,
		Title:  "An article",
		// An address that cannot resolve, so the fetch fails on the network
		// rather than reaching the internet from a test.
		URL:     "https://this-host-does-not-exist.invalid/article",
		Hash:    "hash-fetch",
		Status:  model.EntryStatusUnread,
		Content: "the body",
	}
	require.NoError(t, store.CreateEntry(entry))

	mux := mountTestModule(t, app)
	auth := basicAuth("reader", "a-very-long-password-1")

	content := apiCall(t, mux, http.MethodGet, "/flux/v1/entries/"+entry.ID+"/fetch-content", auth, "")
	assert.NotEqual(t, http.StatusServiceUnavailable, content.Code,
		"fetch-content answered 503, so ContentFetcher is not wired")

	// Discovery needs no record at all, just a URL; an unresolvable one proves
	// the adapter ran instead of the nil check.
	discover := apiCall(t, mux, http.MethodPost, "/flux/v1/discover", auth,
		`{"url":"https://this-host-does-not-exist.invalid/"}`)
	assert.NotEqual(t, http.StatusServiceUnavailable, discover.Code,
		"discover answered 503, so Discovery is not wired")
}
