package proxy

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"

	"github.com/incurl/riff/internal/guard"
)

// # THE ALWAYS-ON RESOURCE GUARD
//
// This binds `internal/guard`'s bounds to PocketBase's router.
//
// ## WHY A ROUTER MIDDLEWARE AND NOT A WRAPPED http.Handler
//
// The obvious place for an outermost bound is `e.Server.Handler`, and
// it does not work: PocketBase's own serve trigger assigns
// `e.Server.Handler = e.Router.BuildMux()` AFTER the OnServe hook chain
// has returned (`apis/serve.go`), so a wrap installed from a handler is
// silently overwritten and the guard never runs. Binding to the ROUTER
// is the seam that survives — `Router.Bind` adds the middleware to
// every route registered on the router, which is what the framework's
// own body-limit and rate-limit middlewares do.
//
// It therefore covers every surface mounted on that router: the memos
// API, the forum, the wiki, Bark, the file surface and the SPA
// catch-all — including routes a module registers by hand, which is
// exactly the set a per-route opt-in would miss.
//
// ## WHY THIS LIVES IN pb/proxy
//
// The rules name riff's own surfaces, so the policy is riff's business
// (the same reasoning as `framework_rate_limit.go`), while the bounds
// themselves are a leaf any surface may ask for (`internal/guard`).

// ResourceGuardPriority runs the guard BEFORE the framework's own
// middlewares that matter for cost.
//
// PocketBase's body-limit middleware runs at
// `DefaultRateLimitMiddlewarePriority + 10`; anything with a LOWER
// priority runs earlier. The guard must be first because its whole
// point is to refuse an expensive request before the framework
// buffers it — and PocketBase's router wraps every body in a
// `RereadableReadCloser` that copies what it reads into an in-memory
// buffer (spilling to disk past 16 MiB), so by the time a handler sees
// the body the allocation has already happened.
const ResourceGuardPriority = -100_000

// ResourceGuardMiddlewareID is the id the middleware binds under, so a
// route can exclude it with `Unbind` if a future surface genuinely
// needs an unbounded body.
const ResourceGuardMiddlewareID = "riffResourceGuard"

// ResourceGuard returns the always-on middleware that bounds a request's
// cost before it reaches a handler.
//
// It applies three things and records a fourth:
//
//  1. A body ceiling, checked against the DECLARED Content-Length before
//     any byte is read, and enforced again by the reader for a body that
//     lies about its length or uses chunked encoding.
//  2. A per-client and a global in-flight ceiling, which is what stops a
//     slow-request flood: an in-flight request holds a goroutine, a
//     socket and its read buffers, so a client that opens many slow
//     requests occupies the machine even at a low request rate.
//  3. A forensic ledger entry for every request and every refusal, so an
//     incident is attributable to an address from the log stream alone.
//
// Nothing here is opt-in. A bound an operator has to remember to enable
// is a bound that is off on the day it is needed.
func ResourceGuard() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id:       ResourceGuardMiddlewareID,
		Priority: ResourceGuardPriority,
		Func: func(e *core.RequestEvent) error {
			if e == nil || e.Request == nil {
				return e.Next()
			}

			decision := guard.Gate(
				e.Request.RemoteAddr,
				e.Request.Header,
				e.Request.URL.Path,
				e.Request.ContentLength,
			)
			// The slot is held for the whole request, including the
			// handler and any streaming it does, and released exactly
			// once when the event unwinds.
			defer decision.Release()

			if !decision.Allowed {
				return refuse(e, decision)
			}

			// Bound the body for the handler. A streaming handler that
			// ignores the ceiling cannot be made to read more than this,
			// and a buffering handler that reads it will see
			// guard.ErrBodyTooLarge rather than an OOM kill.
			guard.WrapBody(e.Request, decision.Limit)

			return e.Next()
		},
	}
}

// refuse answers a guard refusal with the surface's own JSON error
// shape.
//
// The status is the guard's; the body is deliberately generic. A
// refusal must not tell an attacker which bound they hit or how close
// they were to it — the DETAIL goes to the ledger and the log, not to
// the client.
func refuse(e *core.RequestEvent, d guard.Decision) error {
	h := e.Response.Header()
	h.Set("Content-Type", "application/json")
	switch d.Status {
	case http.StatusRequestEntityTooLarge:
		// Closing the connection is what stops a client that keeps
		// sending a body we have already refused.
		h.Set("Connection", "close")
	case http.StatusTooManyRequests:
		h.Set("Retry-After", "1")
	default:
		// A future bound adds a status; nothing extra to set.
	}
	e.Response.WriteHeader(d.Status)
	_, _ = e.Response.Write([]byte(`{"code":` + itoa(int64(d.Status)) +
		`,"message":"` + d.Reason + `"}`))
	return nil
}

// itoa avoids importing strconv for one call site.
func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// InstallResourceGuard binds the guard to the app's router and starts
// the forensic heartbeat.
//
// It is called from main.go's OnServe chain (via BindResourceGuard) so
// the bounds are installed before the listener is bound.
//
// A nil app is a no-op so a test can call it unconditionally.
func InstallResourceGuard(app core.App, heartbeatInterval time.Duration) {
	if app == nil {
		return
	}

	b := guard.Active()
	slog.Info("guard: resource bounds are in force",
		slog.Int64("max_body_bytes", b.MaxBodyBytes),
		slog.Int64("max_upload_bytes", b.MaxBodyBytesUpload),
		slog.Int("max_inflight_per_client", b.MaxInFlightPerClient),
		slog.Int("max_inflight_total", b.MaxInFlightTotal),
	)

	// The heartbeat: a periodic ledger summary in the log stream, so an
	// incident is attributable without an operator having to ask for it.
	// It stays silent while the instance is idle, and it is stopped on
	// BOTH teardown hooks — a test calls ClearBootstrap, which fires
	// OnBootstrapClear but never OnTerminate.
	if heartbeatInterval > 0 {
		stop := guard.StartHeartbeat(heartbeatInterval, 10)
		var stopped bool
		stopOnce := func() {
			if !stopped {
				stopped = true
				stop()
			}
		}
		app.OnTerminate().BindFunc(func(te *core.TerminateEvent) error {
			stopOnce()
			return te.Next()
		})
		app.OnBootstrapClear().BindFunc(func(be *core.BootstrapEvent) error {
			stopOnce()
			return be.Next()
		})
	}
}
