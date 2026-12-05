package miniflux

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/incurl/riff/pb/jobs"
	"github.com/incurl/riff/pb/miniflux/api"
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
		BasePath:  m.opts.Prefix,
		Version:   m.opts.Version,
		Refresher: apiRefresher{module: m},

		// Discovery and content scraping are NOT wired.
		//
		// Both need a `fetcher.RequestBuilder` built from the requesting feed's
		// own settings (its proxy, its cookie, its user agent, whether it may
		// reach a private address). The refresh worker builds one per feed from
		// the handler's options; the API has no feed in hand for a discovery
		// call, and borrowing the instance defaults would silently ignore the
		// caller's SSRF policy.
		//
		// Left nil, `POST /v1/discover` and
		// `GET /v1/entries/{id}/fetch-content` answer 503 with a sentence saying
		// so, which is an honest answer a client can report. An empty result
		// would read as "that site has no feed" and a stored body returned as if
		// freshly fetched would be a lie.
		Discovery:      nil,
		ContentFetcher: nil,
	})

	return server.Mount(r)
}
