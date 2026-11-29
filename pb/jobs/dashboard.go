package jobs

import (
	"net/http"
	"strings"
	"time"

	backliteui "github.com/mikestefanello/backlite/ui"
	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
	"github.com/pocketbase/pocketbase/tools/router"
)

// dashboardSegment is the path the queue dashboard is mounted at, beneath the
// module's base path: `/forum/queue`.
const dashboardSegment = "/queue"

// mountDashboard binds the queue dashboard onto the host router.
//
// The dashboard is Backlite's own UI — a server-rendered list of the running,
// upcoming, succeeded and failed tasks, plus a per-task page with the error
// that failed it. It reads the queue's tables directly, so it shows exactly
// what the dispatcher sees rather than a second, drifting copy.
//
// TWO ROUTES, because the UI's own mux has a pattern for its root AND for its
// sub-pages, and the host router needs the same split: `/forum/queue` is the
// running list, `/forum/queue/{path...}` is everything beneath it. A single
// `{path...}` route would not match the bare path, and a single bare route
// would 404 every page after the first.
//
// Both are administrator-only. The queue's rows name the accounts a task
// concerns (a notification id, a memo id), so the dashboard is not a public
// surface even though it is not sensitive in the way a password reset is.
func (s *Service) mountDashboard(r *router.Router[*core.RequestEvent], opts Options) {
	db := s.sqlDB()
	if db == nil {
		s.logger.Warn("jobs: the queue dashboard is unavailable because the app has no database handle")
		return
	}

	basePath := "/" + strings.Trim(opts.BasePath+dashboardSegment, "/")

	handler, err := backliteui.NewHandler(backliteui.Config{
		DB:       db,
		BasePath: basePath,
		// A task still claimed after this long is shown as stuck. It matches
		// the client's ReleaseAfter, so the dashboard and the dispatcher agree
		// on what "running" means.
		ReleaseAfter: 10 * time.Minute,
	})
	if err != nil {
		s.logger.Warn("jobs: the queue dashboard could not be created", "error", err)
		return
	}

	mux := http.NewServeMux()
	handler.Register(mux)

	serve := func(e *core.RequestEvent) error {
		mux.ServeHTTP(e.Response, e.Request)
		return nil
	}

	// A TOKEN IN THE QUERY STRING, because a browser cannot send an
	// Authorization header on a plain navigation. It mirrors the WebSocket
	// handshake, which accepts `?access_token=` for the same reason: a
	// dashboard nobody can open in a browser is the dead-affordance problem
	// this repository already has a name for.
	//
	// It runs BEFORE the superuser middleware, which reads `e.Auth`; a loader
	// bound after it would be too late.
	loadQueryToken := &hook.Handler[*core.RequestEvent]{
		Func: func(e *core.RequestEvent) error {
			if e.Auth == nil {
				if token := e.Request.URL.Query().Get("access_token"); token != "" {
					if record, err := s.app.FindAuthRecordByToken(token, core.TokenTypeAuth); err == nil {
						e.Auth = record
					}
				}
			}
			return e.Next()
		},
	}

	r.GET(basePath, serve).Bind(loadQueryToken, apis.RequireSuperuserAuth())
	// `/queue/{path...}` is registered as the CATCH-ALL for the dashboard
	// subtree. It is more specific than the SPA's method-less `/{path...}`,
	// so the host router prefers it, and it does not overlap the JSON:API's
	// own catch-all (which lives under the module's `/api/` prefix).
	r.GET(basePath+"/{path...}", serve).Bind(loadQueryToken, apis.RequireSuperuserAuth())

	s.logger.Info("jobs: the queue dashboard is mounted", "path", basePath)
}
