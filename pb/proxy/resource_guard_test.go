package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/guard"
)

// newGuardRouter builds a router with the same event factory PocketBase
// uses, so the test exercises the REAL middleware binding rather than a
// stand-in.
func newGuardRouter(app core.App) *router.Router[*core.RequestEvent] {
	return router.NewRouter(func(w http.ResponseWriter, r *http.Request) (*core.RequestEvent, router.EventCleanupFunc) {
		event := new(core.RequestEvent)
		event.Response = w
		event.Request = r
		event.App = app
		return event, nil
	})
}

// TestResourceGuard_RefusesAnOversizeBodyBeforeTheHandler is the
// end-to-end proof that the guard runs on a real PocketBase router, not
// merely that the function exists.
//
// The wiring is the part that is easy to get wrong: PocketBase assigns
// `e.Server.Handler` AFTER the OnServe chain returns, so a wrap installed
// there is silently discarded and the guard never runs. This drives the
// router's own BuildMux, which is exactly what the production listener
// serves, so a regression in the binding fails here.
func TestResourceGuard_RefusesAnOversizeBodyBeforeTheHandler(t *testing.T) {
	app := newTestApp(t)
	guard.Configure(guard.Bounds{MaxBodyBytes: 64, MaxBodyBytesUpload: 64})
	guard.ResetLedger()
	t.Cleanup(func() {
		guard.Configure(guard.Defaults())
		guard.ResetLedger()
	})

	r := newGuardRouter(app)
	r.Bind(ResourceGuard())
	reached := false
	r.POST("/api/echo", func(e *core.RequestEvent) error {
		reached = true
		return e.String(http.StatusOK, "reached the handler")
	})

	mux, err := r.BuildMux()
	require.NoError(t, err)

	// A body over the ceiling must never reach the handler.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader(strings.Repeat("x", 4096)))
	mux.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code,
		"an oversize body must be refused by the guard, not buffered by the handler")
	assert.False(t, reached, "the handler must not run for an oversize body")
}

// TestResourceGuard_AnOrdinaryRequestStillReachesTheHandler pins that the
// guard does not break normal traffic — a bound that refuses everything
// is not a fix.
func TestResourceGuard_AnOrdinaryRequestStillReachesTheHandler(t *testing.T) {
	app := newTestApp(t)
	guard.Configure(guard.Bounds{MaxBodyBytes: 4096, MaxBodyBytesUpload: 4096})
	guard.ResetLedger()
	t.Cleanup(func() {
		guard.Configure(guard.Defaults())
		guard.ResetLedger()
	})

	r := newGuardRouter(app)
	r.Bind(ResourceGuard())
	r.POST("/api/echo", func(e *core.RequestEvent) error {
		return e.String(http.StatusOK, "reached the handler")
	})

	mux, err := r.BuildMux()
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader("small"))
	mux.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "reached the handler")
}

// TestResourceGuard_ABodyThatLiesAboutItsLengthIsStillBounded pins the
// second half of the body ceiling: a request that declares no length (or
// a small one) and then sends more must still be cut off, because the
// declared-length check alone is trivially bypassed.
func TestResourceGuard_ABodyThatLiesAboutItsLengthIsStillBounded(t *testing.T) {
	app := newTestApp(t)
	guard.Configure(guard.Bounds{MaxBodyBytes: 64, MaxBodyBytesUpload: 64})
	guard.ResetLedger()
	t.Cleanup(func() {
		guard.Configure(guard.Defaults())
		guard.ResetLedger()
	})

	r := newGuardRouter(app)
	r.Bind(ResourceGuard())
	var readErr error
	r.POST("/api/echo", func(e *core.RequestEvent) error {
		buf := make([]byte, 8192)
		_, readErr = e.Request.Body.Read(buf)
		return e.String(http.StatusOK, "ok")
	})

	mux, err := r.BuildMux()
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/echo", strings.NewReader(strings.Repeat("x", 4096)))
	// Pretend the body is tiny, as a chunked request effectively does.
	req.ContentLength = 1
	mux.ServeHTTP(rec, req)

	require.Error(t, readErr, "a body that lies about its length must still be bounded")
	assert.True(t, guard.IsBodyTooLarge(readErr),
		"the refusal must be the size sentinel, so the handler can answer 413 rather than 500")
}

// TestResourceGuard_RefusesWhenTheConcurrencyCeilingIsReached pins the
// second bound on a real router.
func TestResourceGuard_RefusesWhenTheConcurrencyCeilingIsReached(t *testing.T) {
	app := newTestApp(t)
	guard.Configure(guard.Bounds{
		MaxBodyBytes:         4096,
		MaxBodyBytesUpload:   4096,
		MaxInFlightPerClient: 1,
		MaxInFlightTotal:     1,
	})
	guard.ResetLedger()
	t.Cleanup(func() {
		guard.Configure(guard.Defaults())
		guard.ResetLedger()
	})

	r := newGuardRouter(app)
	r.Bind(ResourceGuard())
	// A handler that holds its slot until released, so two requests are
	// genuinely concurrent.
	release := make(chan struct{})
	entered := make(chan struct{})
	r.GET("/api/slow", func(e *core.RequestEvent) error {
		entered <- struct{}{}
		<-release
		return e.String(http.StatusOK, "done")
	})

	mux, err := r.BuildMux()
	require.NoError(t, err)

	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/slow", nil)
		req.RemoteAddr = "203.0.113.1:1111"
		mux.ServeHTTP(rec, req)
		firstDone <- rec
	}()
	<-entered // the first request now holds the only slot.

	// The second, from the same address, must be refused.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/slow", nil)
	req2.RemoteAddr = "203.0.113.1:2222"
	mux.ServeHTTP(rec2, req2)

	assert.Equal(t, http.StatusTooManyRequests, rec2.Code,
		"a second concurrent request beyond the ceiling must be refused")

	close(release)
	<-firstDone
}
