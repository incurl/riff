package miniflux

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/handler"
)

// Subscribing stores the ARTICLES, not just the subscription.
//
// # The report, and the mistake behind it
//
// "0 entries created from subscribing". `store.CreateFeed` writes the feed row and
// never touches `subscription.Entries`, so a new subscription was empty until the
// scheduler happened to poll it — which a reader cannot tell apart from a feed that
// does not work.
//
// Worse, the previous investigation concluded it was fine: the repro printed
// `entries=47`, which was the PARSED feed's slice, not the database. The assertion
// was on the wrong object, so it agreed with a broken path. This test counts the
// rows.

// rssDocumentFor builds a two-item RSS feed whose site link points at the TEST
// server.
//
// The link is not cosmetic: creating a feed runs the icon checker, which fetches the
// site's favicon. A document whose <link> points at a real host makes every run of
// these tests wait on the public internet — measured at ~14s each — and makes them
// depend on a host nobody controls. Pointing it at the loopback server keeps the
// test hermetic and fast.
func rssDocumentFor(baseURL string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
<title>A test feed</title>
<link>` + baseURL + `/</link>
<description>Two items</description>
<item><title>First</title><link>` + baseURL + `/1</link><guid>` + baseURL + `/1</guid><description>one</description></item>
<item><title>Second</title><link>` + baseURL + `/2</link><guid>` + baseURL + `/2</guid><description>two</description></item>
</channel></rss>`
}

// handlerOptionsForLoopback lets the test fetch its own server.
func handlerOptionsForLoopback() handler.Options {
	return handler.Options{
		HTTPClientUserAgent:   "riff-test",
		HTTPClientTimeout:     10 * time.Second,
		HTTPClientMaxBodySize: 4 << 20,
		AllowPrivateNetworks:  true,
	}
}

// TestSubscribe_TheEntriesAreStored is the regression.
func TestSubscribe_TheEntriesAreStored(t *testing.T) {
	var document string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(document))
	}))
	defer server.Close()
	document = rssDocumentFor(server.URL)

	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	category := testCategory(t, store, user.Id)

	feed, localizedErr := handler.CreateFeed(newRefreshStore(store), handlerOptionsForLoopback(), user.Id, &model.FeedCreationRequest{
		FeedURL:    server.URL + "/feed.xml",
		CategoryID: category.ID,
	})
	require.Nil(t, localizedErr, "the feed must be created")
	require.NotNil(t, feed)

	// THE ASSERTION IS ON THE DATABASE, not on what the parser returned.
	entries, err := store.Entries(user.Id, model.EntryQuery{Limit: 100, WithContent: false})
	require.NoError(t, err)
	require.Len(t, entries, 2, "subscribing must store the feed's articles, not only the feed")

	titles := []string{entries[0].Title, entries[1].Title}
	assert.Contains(t, titles, "First")
	assert.Contains(t, titles, "Second")

	for _, entry := range entries {
		assert.Equal(t, feed.ID, entry.FeedID, "each entry must belong to the new feed")
		assert.Equal(t, user.Id, entry.UserID)
		assert.NotEmpty(t, entry.Hash, "the hash is what makes the next poll a no-op instead of a duplicate")
	}
}

// TestSubscribe_APollAfterSubscribeDoesNotDuplicate pins that the stored entries
// are the ones the next poll recognises.
//
// Storing entries at create is only safe because the dedup is by (feed, hash): if
// it were not, every subscription would double on its first refresh.
func TestSubscribe_APollAfterSubscribeDoesNotDuplicate(t *testing.T) {
	var document string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(document))
	}))
	defer server.Close()
	document = rssDocumentFor(server.URL)

	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	category := testCategory(t, store, user.Id)

	feed, localizedErr := handler.CreateFeed(newRefreshStore(store), handlerOptionsForLoopback(), user.Id, &model.FeedCreationRequest{
		FeedURL:    server.URL + "/feed.xml",
		CategoryID: category.ID,
	})
	require.Nil(t, localizedErr)

	// The same entries go through the refresh path, which is what a poll does.
	_, err := newRefreshStore(store).RefreshFeedEntries(user.Id, feed.ID, feed.Entries, true)
	require.NoError(t, err)

	entries, err := store.Entries(user.Id, model.EntryQuery{Limit: 100})
	require.NoError(t, err)
	assert.Len(t, entries, 2, "a re-poll of the same feed must not duplicate its entries")
}
