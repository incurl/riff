package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two out-of-refresh fetches, and the guard that governs both.

// testOptions is an instance configuration pointed at a loopback test server.
//
// AllowPrivateNetworks is ON because the test server is on 127.0.0.1; the guard
// itself is exercised separately below, which is the only way to have both a
// working happy path and a proven guard.
func testOptions() Options {
	return Options{
		HTTPClientUserAgent:   "test-agent",
		HTTPClientTimeout:     5 * time.Second,
		HTTPClientMaxBodySize: 1 << 20,
		AllowPrivateNetworks:  true,
	}
}

// TestFindSubscriptions_FindsTheAdvertisedFeed pins discovery against a real page.
func TestFindSubscriptions_FindsTheAdvertisedFeed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head>
			<link rel="alternate" type="application/rss+xml" title="The Feed" href="/feed.xml">
			</head><body>hello</body></html>`))
	}))
	defer server.Close()

	subs, localizedErr := FindSubscriptions(testOptions(), server.URL)
	require.Nil(t, localizedErr, "discovery reported an error")

	require.Len(t, subs, 1, "the advertised feed must be found")
	assert.Equal(t, "The Feed", subs[0].Title)
	assert.Equal(t, server.URL+"/feed.xml", subs[0].URL)
	assert.Equal(t, "rss", subs[0].Type)
}

// TestFindSubscriptions_HonoursTheSSRFGuard is the test that matters.
//
// Discovery is a fetch on a URL the CALLER supplied, so it must obey the same
// guard as a refresh. A version that assembled its own HTTP client would pass the
// happy path above and quietly turn the instance into a probe for its own private
// network.
//
// # The proof is the PAIR
//
// This and TestFindSubscriptions_FindsTheAdvertisedFeed hit the SAME kind of
// loopback server and differ only in `AllowPrivateNetworks`. One must succeed and
// the other must fail, so an implementation that ignored the option cannot satisfy
// both — it would agree with itself. That is stronger than asserting on the error
// text alone, which is why the message is checked too: it pins WHICH refusal
// fired, so a future failure for an unrelated reason (a timeout, a malformed
// page) cannot be mistaken for the guard working.
func TestFindSubscriptions_HonoursTheSSRFGuard(t *testing.T) {
	var reached bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head></head><body></body></html>`))
	}))
	defer server.Close()

	opts := testOptions()
	opts.AllowPrivateNetworks = false

	_, localizedErr := FindSubscriptions(opts, server.URL)

	require.NotNil(t, localizedErr, "a loopback URL must be refused when the guard is on")
	assert.False(t, reached, "the request must never leave the process")

	cause := localizedErr.Error()
	require.NotNil(t, cause)
	assert.Contains(t, cause.Error(), "private network",
		"the refusal must be the SSRF guard, not some other failure")
}

// TestFetchContent_ExtractsTheArticle pins the scrape.
func TestFetchContent_ExtractsTheArticle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>An article</title></head>
			<body><article><h1>An article</h1>
			<p>This paragraph is long enough that the readability extractor keeps it, because a
			single short line is usually navigation rather than prose.</p>
			<p>And a second paragraph, for the same reason: the extractor scores a document by
			how much real text it carries.</p>
			</article></body></html>`))
	}))
	defer server.Close()

	content, err := FetchContent(testOptions(), FeedHTTPIdentity{FeedURL: server.URL}, server.URL, "")
	require.NoError(t, err)

	assert.Contains(t, content, "This paragraph is long enough",
		"the article body must be what comes back, not the page chrome")
}

// TestFetchContent_HonoursTheSSRFGuard is the second half of the guard proof.
func TestFetchContent_HonoursTheSSRFGuard(t *testing.T) {
	var reached bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body><article><p>text</p></article></body></html>"))
	}))
	defer server.Close()

	opts := testOptions()
	opts.AllowPrivateNetworks = false

	_, err := FetchContent(opts, FeedHTTPIdentity{}, server.URL, "")
	require.Error(t, err, "a loopback URL must be refused when the guard is on")
	assert.False(t, reached, "the request must never leave the process")
}

// TestRequestBuilder_AppliesTheFeedIdentity pins that the shared constructor
// carries the per-feed half as well as the instance defaults.
//
// It asserts on what the SERVER received rather than on the builder's own state,
// for two reasons: the builder's fields are unexported (so there is nothing to
// read from another package), and the failure this guards is silent — a builder
// that dropped the feed's user agent still fetches successfully, just as the
// wrong client, and a site that allows this feed and blocks the default agent
// would answer differently from what a refresh sees.
func TestRequestBuilder_AppliesTheFeedIdentity(t *testing.T) {
	var seenUserAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUserAgent = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body><article><p>text</p></article></body></html>"))
	}))
	defer server.Close()

	_, err := FetchContent(
		testOptions(),
		FeedHTTPIdentity{FeedURL: server.URL, UserAgent: "a-feed-specific-agent"},
		server.URL,
		"",
	)
	require.NoError(t, err)

	assert.Equal(t, "a-feed-specific-agent", seenUserAgent,
		"the feed's own user agent must reach the site, not the instance default")
}

// TestParseFailureContext_NamesWhatTheServerSent pins the diagnostic that turns a
// mystery into an answer.
//
// A parse error alone reads as "this feed is broken". When a CDN or a bot filter
// answers an HTML challenge instead of the feed, the reader needs to know THAT —
// otherwise the only advice anyone can give is "try another reader", which will
// fail the same way from the same address.
func TestParseFailureContext_NamesWhatTheServerSent(t *testing.T) {
	html := []byte("<!DOCTYPE html><html><head><title>Just a moment...</title></head></html>")

	context := parseFailureContext("text/html; charset=UTF-8", html)

	assert.Contains(t, context, "text/html", "the content type is the diagnosis")
	assert.Contains(t, context, "Just a moment", "the snippet shows it was not a feed")

	// Newlines and runs of spaces are collapsed, so the message stays one line.
	assert.NotContains(t, context, "\n")

	// A missing content type is said, not guessed.
	assert.Contains(t, parseFailureContext("", html), "no content type")

	// An empty body is its own case, and must not render an empty snippet.
	assert.Contains(t, parseFailureContext("application/xml", nil), "empty body")
}
