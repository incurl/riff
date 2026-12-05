// Package api serves Miniflux's REST API (v1) for the Miniflux module.
//
// # What this is
//
// Upstream's `internal/api` is a `http.ServeMux` with fifty-odd literal routes,
// a middleware chain that authenticates with basic auth or an `X-Auth-Token`
// API key, and one JSON shape per resource. This package is that surface,
// rewritten onto PocketBase's `RequestEvent`, the module's `model`, and the
// module's `Store`.
//
// # The route table is upstream's, path for path
//
// A Miniflux client is written against those paths, so a renamed or re-shaped
// route is a client that silently stops working. Every route in
// `upstream/internal/api/api.go`'s `NewHandler` is registered here with the
// same method and the same `{param}` spelling, which is also why the paths are
// written out one per line in `mount` rather than generated from a table: a
// reader comparing this file with upstream's should be able to do it by eye.
//
// # What is different, and why
//
// Authentication is the instance's, not a second credential store: a PocketBase
// auth token, a `memos_pat_*` personal access token, or the basic-auth form a
// Miniflux client sends are all resolved to the same `users` record (see
// `auth.go`). There is no `users.api_key` column, so `POST /v1/api-keys` mints a
// personal access token instead — a revocable token the SPA's account settings
// lists beside the ones it created, rather than a second kind of secret.
//
// Upstream's `POST /v1/users` and the rest of its admin surface are served, but
// they operate on PocketBase accounts: creating a user creates a `users`
// record, and the password is PocketBase's.
package api

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
)

// Options configure an API Server.
type Options struct {
	// BasePath is the module's mount point, so the router can be handed a
	// prefix rather than assuming `/flux`.
	BasePath string

	// Version is what `GET /v1/version` reports, and the module's own version
	// is the honest answer here: it is not upstream's build.
	Version string

	// Refresher enqueues a feed refresh. A nil value makes the refresh routes
	// answer 503 rather than pretend to have queued something.
	Refresher Refresher

	// Discovery resolves a site URL or a feed URL to subscriptions.
	//
	// It is an interface rather than a call to the subscription package so
	// this package stays testable without a network, and so a caller can
	// supply a stricter or an offline implementation.
	Discovery Discovery

	// ContentFetcher re-scrapes an article for `GET
	// /v1/entries/{entryID}/fetch-content`. A nil value makes that route answer
	// 503 rather than return the stored body as if it had been re-fetched.
	ContentFetcher ContentFetcher

	// MaxEntriesPerPage caps `limit` on the entry endpoints. Zero means the
	// model's own cap.
	MaxEntriesPerPage int
}

// Refresher enqueues a feed refresh.
type Refresher interface {
	// RefreshFeed enqueues one feed. An empty feedID means every feed of the
	// user, which is what `PUT /v1/feeds/refresh` asks for.
	RefreshFeed(userID, feedID string) error
}

// Discovery resolves subscriptions from a URL.
type Discovery interface {
	// Discover returns the subscriptions a URL names.
	Discover(userID, url string) ([]DiscoveredSubscription, error)
}

// DiscoveredSubscription is one result of `POST /v1/discover`.
//
// Upstream's shape, field for field: the field names are what a client reads.
type DiscoveredSubscription struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Type  string `json:"type"`
}

// Server serves the v1 REST API.
type Server struct {
	app   core.App
	store Store
	opts  Options
}

// NewServer builds an API server.
func NewServer(app core.App, store Store, opts Options) *Server {
	if opts.MaxEntriesPerPage <= 0 {
		opts.MaxEntriesPerPage = maxEntriesPerPage
	}
	return &Server{app: app, store: store, opts: opts}
}

// Mount registers every v1 route on the router.
//
// The paths are upstream's. See the package comment for why they are written out
// rather than built from a table.
func (s *Server) Mount(r *router.Router[*core.RequestEvent]) error {
	prefix := s.opts.BasePath + "/v1"

	// Users.
	r.POST(prefix+"/users", s.createUserHandler)
	r.GET(prefix+"/users", s.listUsersHandler)
	r.GET(prefix+"/users/{identifier}", s.getUserHandler)
	r.PUT(prefix+"/users/{userID}", s.updateUserHandler)
	r.DELETE(prefix+"/users/{userID}", s.removeUserHandler)
	r.PUT(prefix+"/users/{userID}/mark-all-as-read", s.markUserAsReadHandler)
	r.GET(prefix+"/me", s.currentUserHandler)

	// Categories.
	r.POST(prefix+"/categories", s.createCategoryHandler)
	r.GET(prefix+"/categories", s.listCategoriesHandler)
	r.PUT(prefix+"/categories/{categoryID}", s.updateCategoryHandler)
	r.DELETE(prefix+"/categories/{categoryID}", s.removeCategoryHandler)
	r.PUT(prefix+"/categories/{categoryID}/mark-all-as-read", s.markCategoryAsReadHandler)
	r.GET(prefix+"/categories/{categoryID}/feeds", s.categoryFeedsHandler)
	r.PUT(prefix+"/categories/{categoryID}/refresh", s.refreshCategoryHandler)
	r.GET(prefix+"/categories/{categoryID}/entries", s.categoryEntriesHandler)
	r.GET(prefix+"/categories/{categoryID}/entries/{entryID}", s.categoryEntryHandler)

	// Feeds.
	r.POST(prefix+"/discover", s.discoverHandler)
	r.POST(prefix+"/feeds", s.createFeedHandler)
	r.GET(prefix+"/feeds", s.listFeedsHandler)
	r.GET(prefix+"/feeds/counters", s.feedCountersHandler)
	r.PUT(prefix+"/feeds/refresh", s.refreshAllFeedsHandler)
	r.PUT(prefix+"/feeds/{feedID}/refresh", s.refreshFeedHandler)
	r.GET(prefix+"/feeds/{feedID}", s.getFeedHandler)
	r.PUT(prefix+"/feeds/{feedID}", s.updateFeedHandler)
	r.DELETE(prefix+"/feeds/{feedID}", s.removeFeedHandler)
	r.GET(prefix+"/feeds/{feedID}/icon", s.feedIconHandler)
	r.PUT(prefix+"/feeds/{feedID}/mark-all-as-read", s.markFeedAsReadHandler)
	r.GET(prefix+"/feeds/{feedID}/entries", s.feedEntriesHandler)
	r.POST(prefix+"/feeds/{feedID}/entries/import", s.importFeedEntryHandler)
	r.GET(prefix+"/feeds/{feedID}/entries/{entryID}", s.feedEntryHandler)

	// OPML.
	r.GET(prefix+"/export", s.exportHandler)
	r.POST(prefix+"/import", s.importHandler)

	// Entries.
	r.GET(prefix+"/entries/ids", s.entryIDsHandler)
	r.GET(prefix+"/entries", s.listEntriesHandler)
	r.PUT(prefix+"/entries", s.updateEntriesHandler)
	r.GET(prefix+"/entries/{entryID}", s.getEntryHandler)
	r.PUT(prefix+"/entries/{entryID}", s.updateEntryHandler)
	r.PUT(prefix+"/entries/{entryID}/bookmark", s.toggleStarredHandler)
	r.PUT(prefix+"/entries/{entryID}/star", s.toggleStarredHandler)
	r.POST(prefix+"/entries/{entryID}/share", s.shareEntryHandler)
	r.DELETE(prefix+"/entries/{entryID}/share", s.unshareEntryHandler)
	r.POST(prefix+"/entries/{entryID}/save", s.saveEntryHandler)
	r.GET(prefix+"/entries/{entryID}/fetch-content", s.fetchContentHandler)

	// History.
	//
	// Both verbs, because upstream accepts both: PUT is what its own client
	// sends and DELETE is what its documentation shows.
	r.PUT(prefix+"/flush-history", s.flushHistoryHandler)
	r.DELETE(prefix+"/flush-history", s.flushHistoryHandler)

	// Icons, enclosures, integrations, version, API keys.
	r.GET(prefix+"/icons/{iconID}", s.iconHandler)
	r.GET(prefix+"/enclosures/{enclosureID}", s.enclosureHandler)
	r.PUT(prefix+"/enclosures/{enclosureID}", s.updateEnclosureHandler)
	r.GET(prefix+"/integrations/status", s.integrationsStatusHandler)
	r.GET(prefix+"/version", s.versionHandler)
	r.POST(prefix+"/api-keys", s.createAPIKeyHandler)
	r.GET(prefix+"/api-keys", s.listAPIKeysHandler)
	r.DELETE(prefix+"/api-keys/{apiKeyID}", s.deleteAPIKeyHandler)

	return nil
}

// errNotFound is what a handler returns for a record the caller may not read.
//
// The same answer for "no such row" and "not yours" on purpose: telling them
// apart is how an API confirms that somebody else's row exists.
var errNotFound = errors.New("no such record")
