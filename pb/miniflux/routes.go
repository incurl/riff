package miniflux

import (
	"net/http"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/incurl/riff/pb/miniflux/ui"
)

// mount registers the module's routes.
//
// ALL PATTERNS CARRY AN EXPLICIT METHOD. Go's http.ServeMux (which this router
// wraps) panics when two overlapping patterns are registered without one being
// strictly more specific, and riff's SPA catch-all is a METHOD-LESS
// "/{path...}". A method-less "/flux/{path...}" would be a sibling of that
// pattern rather than a child, and the process would not start — the same trap
// pb/bark documents for /bark/mcp and pb/leafwiki for /wiki.
//
// A path under /flux that is NOT registered here answers with the SPA shell and
// a 200, because the catch-all is the least specific route in the mux. That is
// fine for a page a reader navigates to (the shell is what they want) and it is
// why every route the REST API and the SPA actually call must be registered: an
// unrouted API path is markup parsed as JSON, not a 404.
func (m *Module) mount(r *router.Router[*core.RequestEvent]) error {
	prefix := m.opts.Prefix

	// A liveness probe. Public, because a load balancer cannot authenticate and
	// an unhealthy instance is the one thing that must answer without a
	// credential.
	r.GET(prefix+"/healthcheck", m.healthcheckHandler)

	// The operator's view of the poller: queue depth, feed health, the last
	// poll. Administrator-only, because it names accounts and feed URLs.
	r.GET(prefix+"/status", m.statusHandler)

	// The REST API (Miniflux's own v1 surface).
	//
	// Mounted before the reader's UI so a route the two could share is the API's:
	// a client speaking JSON must never be answered with markup.
	if err := m.mountAPI(r); err != nil {
		return err
	}

	// The reader's web interface.
	//
	// It is built here rather than in the module's constructor because it needs
	// the template engine parsed, which is cheap once but wrong to do on a boot
	// that turns out to fail later — and because a mount error is a serve error,
	// which is where it belongs.
	if err := m.mountUI(r); err != nil {
		return err
	}

	return nil
}

// mountUI builds and mounts the reader's web interface.
func (m *Module) mountUI(r *router.Router[*core.RequestEvent]) error {
	server, err := ui.NewServer(m.app, &uiStore{store: m.store}, ui.Options{
		BasePath:                m.opts.Prefix,
		Refresher:               apiRefresher{module: m},
		HandlerOptions:          m.handlerOptions(),
		FeedCreator:             uiFeedCreator{module: m},
		RootURL:                 m.settings.InstanceURL,
		Version:                 m.opts.Version,
		APIEnabled:              true,
		MediaProxyMode:          m.settings.MediaProxyMode,
		MediaProxyResourceTypes: m.settings.MediaProxyResourceTypes,
		DefaultUserAgent:        m.settings.UserAgent,
	})
	if err != nil {
		return errors.Wrap(err, "miniflux: could not build the web interface")
	}

	server.Mount(r)
	return nil
}

// healthcheckHandler answers 200 while the module is mounted.
//
// It deliberately does NOT check the database or the queue: a probe that fails
// because a background worker is unhealthy would take a machine out of rotation
// while readers can still read their feeds. Those signals belong on /status,
// which an operator reads deliberately.
func (m *Module) healthcheckHandler(e *core.RequestEvent) error {
	return e.JSON(http.StatusOK, map[string]any{
		"status":  "ok",
		"version": m.opts.Version,
	})
}
