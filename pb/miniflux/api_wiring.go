package miniflux

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/incurl/riff/pb/jobs"
	"github.com/incurl/riff/pb/miniflux/api"
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/handler"
)

// The adapters between the REST API and the module.
//
// `pb/miniflux/api` declares what it needs as interfaces (a refresher, discovery,
// a content fetcher) rather than importing this package, so the API can be tested
// without a queue or a network. This is where the real implementations are
// plugged in — the same shape `ui_store.go` uses for the reader's web interface.

// apiRefresher adapts the module's queue to the API's Refresher.
type apiRefresher struct {
	module *Module
}

// RefreshFeed enqueues a poll.
//
// An EMPTY feed id means every feed of the caller, which is what upstream's
// `PUT /v1/feeds/refresh` asks for. The enqueue helper takes one feed, so the
// fan-out happens here rather than being a second meaning bolted onto it.
func (r apiRefresher) RefreshFeed(userID, feedID string) error {
	if feedID != "" {
		return jobs.EnqueueMinifluxRefresh(r.module.app, userID, feedID, false)
	}

	feeds, err := r.module.store.Feeds(userID)
	if err != nil {
		return errors.Wrap(err, "miniflux: could not list the feeds to refresh")
	}

	// A feed that fails to enqueue does not stop the rest: one broken queue row
	// must not cancel a refresh the reader asked for on fifty feeds.
	var firstErr error
	for _, feed := range feeds {
		if feed == nil {
			continue
		}
		if enqueueErr := jobs.EnqueueMinifluxRefresh(r.module.app, userID, feed.ID, false); enqueueErr != nil {
			if firstErr == nil {
				firstErr = enqueueErr
			}
		}
	}
	return firstErr
}

// mountAPI builds and mounts the REST API.
func (m *Module) mountAPI(r *router.Router[*core.RequestEvent]) error {
	server := api.NewServer(m.app, m.store, api.Options{
		BasePath:       m.opts.Prefix,
		Version:        m.opts.Version,
		Refresher:      apiRefresher{module: m},
		Discovery:      apiDiscovery{module: m},
		ContentFetcher: apiContentFetcher{module: m},
	})

	return server.Mount(r)
}

// apiDiscovery adapts the ported subscription finder to the API's Discovery.
//
// # Discovery has no feed, and that is the correct configuration
//
// The other fetches build their HTTP identity from a stored feed. Discovery runs
// BEFORE one exists — the reader pasted a site URL — so the instance defaults are
// the only settings there are, and they are the right ones. What is NOT optional
// is the SSRF policy: it comes from the same `handler.Options` every other fetch
// uses, so a site that resolves to a private address is refused here too.
type apiDiscovery struct {
	module *Module
}

// Discover returns the subscriptions a URL names.
func (d apiDiscovery) Discover(userID, url string) ([]api.DiscoveredSubscription, error) {
	// The user id is not needed: a discovery request reaches a third-party site
	// with the INSTANCE's settings, exactly as upstream's does. It is in the
	// signature so a future per-response cache has somewhere to key.
	_ = userID

	subs, localizedError := handler.FindSubscriptions(d.module.handlerOptions(), url)
	if localizedError != nil {
		if cause := localizedError.Error(); cause != nil {
			return nil, cause
		}
		return nil, errors.New("miniflux: subscription discovery failed")
	}

	found := make([]api.DiscoveredSubscription, 0, len(subs))
	for _, sub := range subs {
		found = append(found, api.DiscoveredSubscription{
			Title: sub.Title,
			URL:   sub.URL,
			Type:  sub.Type,
		})
	}
	return found, nil
}

// apiContentFetcher adapts the ported scraper to the API's ContentFetcher.
type apiContentFetcher struct {
	module *Module
}

// FetchContent re-extracts an entry's article.
//
// The feed is loaded because the identity AND the scraper rules both live on it:
// re-scraping with the instance's user agent instead of the feed's would let a
// site that allows this feed and blocks the default agent answer differently from
// what a refresh sees.
func (f apiContentFetcher) FetchContent(entry *model.Entry) (string, error) {
	feed, err := f.module.store.FeedByID(entry.UserID, entry.FeedID)
	if err != nil {
		return "", errors.Wrap(err, "miniflux: could not load the entry's feed")
	}

	return handler.FetchContent(
		f.module.handlerOptions(),
		handler.IdentityFromFeed(feed),
		entry.URL,
		feed.ScraperRules,
	)
}

// uiFeedCreator adapts the ported create-feed flow to the web UI.
//
// # The form really fetches the URL
//
// `handler.CreateFeed` downloads the URL, parses it as a feed and fails with the
// reason when it cannot. That is the difference between a subscription that works
// and a row the reader added that will never produce an article — and it is also
// what applies every per-feed option the form carries (proxy, cookie, user agent,
// the rules), because they are what the fetch is built from.
//
// The fetch goes through the same `handler.RequestBuilder` as a refresh, so it is
// guarded by the same SSRF policy: a URL that resolves to a private address is
// refused here too.
type uiFeedCreator struct {
	module *Module
}

// CreateFeed creates a subscription.
func (c uiFeedCreator) CreateFeed(userID string, request *model.FeedCreationRequest) error {
	_, localizedError := handler.CreateFeed(
		newRefreshStore(c.module.store),
		c.module.handlerOptions(),
		userID,
		request,
	)
	if localizedError == nil {
		return nil
	}

	// The wrapper's message is translated at render time and its cause is the
	// untranslated error; the cause is what a sentence for the reader can carry.
	if cause := localizedError.Error(); cause != nil {
		return cause
	}
	return errors.New("miniflux: the feed could not be created")
}
