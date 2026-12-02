package api

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// Mount registers the JSON:API routes on a router.
//
// Every pattern carries an explicit method. Go's http.ServeMux (which
// this router wraps) panics when two overlapping patterns are registered
// without one being strictly more specific, and the riff SPA catch-all
// is a method-less "/{path...}". A method-less "/forum/api/{path...}"
// would be a sibling of that pattern, not a child, and the process would
// not start.
func (s *Server) Mount(r *router.Router[*core.RequestEvent]) {
	s.mountRoutes(newRouteRegistrar(r, s))
}

// RouteRegistrar registers a route.
//
// It is the seam the request cache is installed on: the API's routes are
// registered through it, and it binds the cache middleware to EACH route
// rather than to the router's group.
//
// # Why the middleware is ROUTE-level
//
// A middleware on the ROOT router group is inherited by every route
// registered on it, including the SPA's method-less catch-all — the least
// specific pattern in the mux. The forum's own catch-all
// (`GET /forum/api/{path...}`, the JSON:API 404) then stops answering:
// every unrouted API path answered 200 with an empty body instead of a 404,
// and every authenticated API path answered 200 with no resource.
//
// The route-level form attaches to the routes the forum owns and to nothing
// else.
//
// # Why the middleware calls e.Next()
//
// The hook chain is built by `Trigger`, which wires each handler to the next
// and then calls `event.Next()` ONCE. A handler that returns without calling
// it never runs the route's action, so the request answers 200 with an empty
// body. The failure looks like "the route is not registered" — which is
// why it is recorded here rather than left to the next reader.
type RouteRegistrar interface {
	// GET registers a GET route.
	GET(path string, action func(e *core.RequestEvent) error)
	// POST registers a POST route.
	POST(path string, action func(e *core.RequestEvent) error)
	// PATCH registers a PATCH route.
	PATCH(path string, action func(e *core.RequestEvent) error)
	// PUT registers a PUT route.
	PUT(path string, action func(e *core.RequestEvent) error)
	// DELETE registers a DELETE route.
	DELETE(path string, action func(e *core.RequestEvent) error)
}

// routeRegistrar binds the request caches to each route it registers.
type routeRegistrar struct {
	router *router.Router[*core.RequestEvent]
}

// newRouteRegistrar returns a registrar that binds the request caches.
//
// The caches are installed in the REQUEST CONTEXT, so they are per request by
// construction:
//
//   - The permission cache: every permission check reads the permission
//     table, and the answer depends only on the caller's GROUPS and the
//     ACTION. A listing asks several questions per post, so without the
//     cache the same handful of rows were read once per post.
//
//   - The plugins' request cache: a plugin's attributes are computed for
//     EVERY resource of a type on a page, and several of them are usually
//     ONE question (the gamification plugin's three vote attributes are the
//     post's tally and the reader's own vote). The cache lets them share a
//     read.
//
// A request-scoped cache is deliberate, and not an app-level one with
// invalidation: the permission table changes only when an administrator
// saves it, and a cache that outlived a request would keep serving the OLD
// answer to the very next one — so an administrator who revoked a
// permission would watch it still work. Invalidating correctly means
// hooking every write path, and a missed hook is a permission that outlives
// its revocation.
func newRouteRegistrar(r *router.Router[*core.RequestEvent], _ *Server) RouteRegistrar {
	return &routeRegistrar{router: r}
}

// withRequestCaches is the middleware the registrar binds to every route.
//
// It MUST call `e.Next()`. The hook chain is built by `Trigger`, which wires
// each handler to the next one and then calls `event.Next()` once; a handler
// that returns WITHOUT calling it never runs the route's action — the
// request answers 200 with an empty body, and every route the middleware was
// bound to looks broken. That is not a subtle failure: it is the shape of a
// middleware that forgot the one line that continues the chain.
func withRequestCaches(e *core.RequestEvent) error {
	ctx := e.Request.Context()
	ctx = domain.WithPermissionCache(ctx)
	ctx = plugin.WithRequestCache(ctx)
	// The page's resource ids, handed to the plugins so their
	// per-resource reads can be batched. The batch is primed by the
	// handler that knows the page — the listing handler — so the first
	// discussion that asks for its subscription gets the whole page's.
	ctx = plugin.WithBatch(ctx)
	// The batched relations of the discussions a page holds. The batch is
	// primed by the handler that knows the page, so the first discussion
	// that asks for its posts or its tags gets the whole page's.
	ctx = withDiscussionRelations(ctx)

	e.Request = e.Request.WithContext(ctx)

	return e.Next()
}

// GET registers a GET route with the request caches bound.
func (reg *routeRegistrar) GET(path string, action func(e *core.RequestEvent) error) {
	reg.router.GET(path, action).BindFunc(withRequestCaches)
}

// POST registers a POST route with the request caches bound.
func (reg *routeRegistrar) POST(path string, action func(e *core.RequestEvent) error) {
	reg.router.POST(path, action).BindFunc(withRequestCaches)
}

// PATCH registers a PATCH route with the request caches bound.
func (reg *routeRegistrar) PATCH(path string, action func(e *core.RequestEvent) error) {
	reg.router.PATCH(path, action).BindFunc(withRequestCaches)
}

// PUT registers a PUT route with the request caches bound.
func (reg *routeRegistrar) PUT(path string, action func(e *core.RequestEvent) error) {
	reg.router.PUT(path, action).BindFunc(withRequestCaches)
}

// DELETE registers a DELETE route with the request caches bound.
func (reg *routeRegistrar) DELETE(path string, action func(e *core.RequestEvent) error) {
	reg.router.DELETE(path, action).BindFunc(withRequestCaches)
}

// mountRoutes registers the JSON:API routes through the registrar.
func (s *Server) mountRoutes(r RouteRegistrar) {
	api := s.apiPath

	// --- the forum document -------------------------------------------
	// The frontend's boot sequence fetches this to learn the API URL,
	// the base path and the caller.
	//
	// The trailing-slash form is a SUBTREE match in Go's http.ServeMux
	// ("/" acts as an anonymous "...\/" wildcard), so registering it
	// would answer EVERY unrouted path under /forum/api/ with the forum
	// document. That is worse than a 404: the document's `data` is a
	// single object rather than an array, so a caller that asked for a
	// list (the frontend's `store.find`) gets one object back, and the
	// `Promise.all([...])` that destructures the answer fails with
	// "e is not iterable".
	//
	// The forum document is served at the exact path instead, and the
	// API's own catch-all answers everything else with a JSON:API 404.
	r.GET(api, s.showForumHandler)

	// --- discussions ---------------------------------------------------
	r.GET(api+"/discussions", s.listDiscussionsHandler)
	r.POST(api+"/discussions", s.createDiscussionHandler)
	r.GET(api+"/discussions/{id}", s.showDiscussionHandler)
	r.PATCH(api+"/discussions/{id}", s.updateDiscussionHandler)
	r.DELETE(api+"/discussions/{id}", s.deleteDiscussionHandler)
	// The POST twin, because the frontend does not send a PATCH or a
	// DELETE: it turns every method other than GET and POST into a POST
	// with an `X-HTTP-Method-Override` header (see the core's
	// `Application.request`). The handler resolves the effective method
	// itself and dispatches on it.
	//
	// Without the POST twin the request matches no route at all and
	// answers 404, so the frontend reports "That resource does not
	// exist" for an edit that is perfectly ordinary.
	//
	// The update and the delete share ONE POST pattern because the
	// frontend sends both to the same path: they are told apart by the
	// override header, not by the URL.
	r.POST(api+"/discussions/{id}", s.discussionWriteHandler)

	// --- posts ---------------------------------------------------------
	r.GET(api+"/posts", s.listPostsHandler)
	r.POST(api+"/posts", s.createPostHandler)
	r.GET(api+"/posts/{id}", s.showPostHandler)
	r.PATCH(api+"/posts/{id}", s.updatePostHandler)
	r.DELETE(api+"/posts/{id}", s.deletePostHandler)
	// The POST twin, for the same `X-HTTP-Method-Override` reason as
	// the discussions above.
	r.POST(api+"/posts/{id}", s.postWriteHandler)

	// --- users ---------------------------------------------------------
	r.GET(api+"/users", s.listUsersHandler)
	r.GET(api+"/users/{id}", s.showUserHandler)
	r.PATCH(api+"/users/{id}", s.updateUserHandler)
	// The POST twin, for the same `X-HTTP-Method-Override` reason. This
	// is the route the settings page writes through: `User.savePreferences`
	// calls `Model.save()`, which sends a PATCH — and the frontend
	// rewrites it to a POST, so without this twin the preferences save
	// answered 404 ("That resource does not exist") and the user's
	// settings silently never persisted.
	r.POST(api+"/users/{id}", s.updateUserHandler)
	// The avatar, for the same reason the profile write has a POST twin: the
	// frontend's `AvatarEditor` sends the upload as a POST (fine) and the
	// removal as a DELETE, which `Application.request` rewrites into a POST
	// carrying `X-HTTP-Method-Override`. One handler dispatches on the
	// effective method, so a POST that names no override is an upload and a
	// POST that names DELETE clears the picture.
	r.POST(api+"/users/{id}/avatar", s.avatarHandler)
	r.DELETE(api+"/users/{id}/avatar", s.avatarHandler)
	// The reset is registered for POST as well as DELETE, because the
	// frontend does not send a DELETE: it turns every method other than
	// GET and POST into a POST with an `X-HTTP-Method-Override` header
	// (see the core's `Application.request`). The handler resolves the
	// effective method itself.
	//
	// The route carries an explicit method on purpose. A method-less
	// pattern conflicts with the SPA's method-less catch-all in
	// http.ServeMux, and that panic takes the process down.
	r.DELETE(api+"/users/{id}/notification-preferences", s.resetNotificationPreferencesHandler)
	r.POST(api+"/users/{id}/notification-preferences", s.resetNotificationPreferencesHandler)

	// --- groups --------------------------------------------------------
	r.GET(api+"/groups", s.listGroupsHandler)
	r.GET(api+"/groups/{id}", s.showGroupHandler)
	// The reorder is registered for POST as well, because the frontend
	// does not send a PATCH: it turns every method other than GET and
	// POST into a POST with an `X-HTTP-Method-Override` header (see
	// the core's `Application.request`). The handler resolves the
	// effective method itself.
	r.POST(api+"/groups/order", s.orderGroupsHandler)

	// --- notifications -------------------------------------------------
	r.GET(api+"/notifications", s.listNotificationsHandler)
	// The "delete all" endpoint. It is registered for POST as well,
	// because the frontend does not send a DELETE: it turns every method
	// other than GET and POST into a POST with an
	// `X-HTTP-Method-Override` header (see the core's
	// `Application.request`). The handler resolves the effective method
	// itself.
	r.DELETE(api+"/notifications", s.deleteAllNotificationsHandler)
	r.POST(api+"/notifications", s.deleteAllNotificationsHandler)
	r.POST(api+"/notifications/read", s.readAllNotificationsHandler)
	r.PATCH(api+"/notifications/{id}", s.readNotificationHandler)
	// The POST twin, for the same `X-HTTP-Method-Override` reason.
	r.POST(api+"/notifications/{id}", s.readNotificationHandler)

	// --- extensions ----------------------------------------------------
	// The admin application's enable/disable toggle. The id in the URL
	// is the FLATTENED one (`vendor-name`), because it is a path
	// segment and the raw id (`vendor/name`) would be two of them.
	//
	// The POST twin is here for the same `X-HTTP-Method-Override`
	// reason as the other write routes: the frontend rewrites a PATCH
	// into a POST, and PocketBase's router matches on the real method
	// before any handler runs.
	r.PATCH(api+"/extensions/{id}", s.updateExtensionHandler)
	r.POST(api+"/extensions/{id}", s.updateExtensionHandler)

	// --- the streaming check --------------------------------------------
	// The admin dashboard asks the server for a few events a moment
	// apart, and SEES whether they arrive apart too. It is how the
	// dashboard tells a server that streams from one that a proxy
	// holds back.
	//
	// The route is upstream's `CheckStreamingController`, and it
	// answers with NDJSON rather than a JSON:API document — see
	// pb/flarum/api/handlers_stream.go.
	r.GET(api+"/streaming-check", s.streamingCheckHandler)

	// The cache clear is a DELETE, and the frontend rewrites it into
	// a POST with the method in `X-HTTP-Method-Override` — so the
	// route is registered for both verbs, and the POST twin resolves
	// the effective method itself.
	r.DELETE(api+"/cache", s.clearCacheHandler)
	r.POST(api+"/cache", s.clearCacheHandler)

	// --- settings ------------------------------------------------------
	// The settings surface is NOT a JSON:API resource: upstream's
	// admin application posts a bare settings map and expects an empty
	// 204, so the handlers read a flat object rather than a resource
	// document. See pb/flarum/api/handlers_admin.go.
	//
	// The reset is registered for POST as well as DELETE, for the same
	// `X-HTTP-Method-Override` reason as the group reorder above. The
	// POST route resolves the effective method itself, because
	// PocketBase's router matches on the real method before any handler
	// runs, so a POST-with-override never reaches the DELETE route.
	r.POST(api+"/settings", s.settingsHandler)
	r.DELETE(api+"/settings", s.deleteSettingsHandler)

	// --- permissions ---------------------------------------------------
	// The permission grid's save. The body names the permission and the
	// groups that hold it, and the answer is an empty 204 — upstream's
	// `SetPermissionController`.
	r.POST(api+"/permission", s.setPermissionHandler)

	// --- the queue ------------------------------------------------------
	// Upstream's admin application reads the queue through these paths
	// (`QueueWidget.tsx`, `FailedJobsModal.tsx` and the pause switches on
	// `AdvancedPage.tsx`), so they are part of the contract even though the
	// engine behind them is this port's own (`pb/jobs`, Backlite).
	//
	// The stats and the failed list are plain JSON — upstream's shapes, not
	// JSON:API documents — and every route is administrator-only.
	r.GET(api+"/queue/stats", s.queueStatsHandler)
	r.GET(api+"/queue/failed", s.queueFailedHandler)
	r.POST(api+"/queue/failed/retry", s.queueRetryAllHandler)
	r.POST(api+"/queue/failed/{id}/retry", s.queueRetryHandler)
	// The forget route is registered for both verbs: the frontend rewrites a
	// DELETE into a POST with `X-HTTP-Method-Override`, and the POST twin
	// resolves the effective method itself.
	r.DELETE(api+"/queue/failed/{id}", s.queueForgetHandler)
	r.POST(api+"/queue/failed/{id}", s.queueForgetHandler)
	r.POST(api+"/queue/pause", s.queuePauseHandler)

	// --- mail ----------------------------------------------------------
	// The admin application's mail page fetches this on mount, so the
	// route has to exist: a 404 leaves `response.data` undefined and the
	// page throws on it.
	r.GET(api+"/mail/settings", s.showMailSettingsHandler)

	// The Mail page's "send test email" button. It sends through the
	// instance's mailer and answers with its error, so the page can show what
	// the provider refused rather than a generic failure.
	r.POST(api+"/mail/test", s.sendTestMailHandler)

	// --- access tokens --------------------------------------------------
	// The user security page lists the caller's access tokens. The
	// route has to exist: the page destructures the answer with
	// `Promise.all([...])`, and anything that is not an iterable fails
	// with "e is not iterable".
	r.GET(api+"/access-tokens", s.listAccessTokensHandler)

	// --- the API's own catch-all -----------------------------------------
	// Everything under /forum/api/ that no route above claims answers
	// with a JSON:API 404.
	//
	// The catch-all is NOT optional. Without it, an unrouted API path
	// falls through to the memos SPA's catch-all, which answers with
	// the SPA's index.html and a 200 — and the frontend's request
	// helper throws only on a non-2xx, so the caller parses a page of
	// markup as if it were data.
	//
	// It is registered per method, because a method-less pattern
	// conflicts with the SPA's method-less catch-all in http.ServeMux
	// and the panic takes the process down.
	r.GET(api+"/{path...}", s.notFoundHandler)
	r.POST(api+"/{path...}", s.notFoundHandler)
	r.PATCH(api+"/{path...}", s.notFoundHandler)
	r.PUT(api+"/{path...}", s.notFoundHandler)
	r.DELETE(api+"/{path...}", s.notFoundHandler)
}
