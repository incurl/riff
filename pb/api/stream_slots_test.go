package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// # WHY THESE TESTS EXIST
//
// An SSE stream is not a request that finishes; it is a STANDING
// allocation — a goroutine parked on a select, a socket, and a broker
// client with a channel — for as long as the caller holds the
// connection. Nothing in the request path bounds how many exist, so a
// caller who opens many streams occupies the machine indefinitely at a
// request rate of almost zero: no flood in the logs, no error anywhere,
// and a machine that stops answering.
//
// The V0 handler had NO identity check at all, so an anonymous caller
// could do it with no credential. These tests pin both halves.

// TestTheV0StreamRefusesAnAnonymousCaller pins the hole that was there:
// the V0 stream (`/memos/api/sse`) accepted an anonymous caller, so the
// exhaustion needed no credential at all.
//
// The request carries a CANCELLABLE context on purpose. If the gate ever
// regresses, the handler opens a stream and blocks on its heartbeat
// ticker forever — which is precisely the attack — so without the cancel
// this test would hang until the package timeout instead of failing.
// Mutation-checked: removing the gate turns this red rather than hanging.
func TestTheV0StreamRefusesAnAnonymousCaller(t *testing.T) {
	app := newTestApp(t)

	r := router.NewRouter[*core.RequestEvent](eventFactoryFor(app))
	r.GET("/memos/api/sse", sseProxyHandler(app))
	mux, err := r.BuildMux()
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	req := httptest.NewRequest(http.MethodGet, "/memos/api/sse", nil).WithContext(ctx)
	w := httptest.NewRecorder()

	// Run in a goroutine so a regression fails fast instead of hanging
	// the whole package.
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(w, req)
	}()

	select {
	case <-done:
		assert.Equal(t, http.StatusUnauthorized, w.Code,
			"an anonymous caller must not open the V0 stream: %s", w.Body.String())
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the V0 stream accepted an anonymous caller and held the connection: " +
			"the auth gate is missing (this is the exhaustion the bound exists to stop)")
	}
}

// TestTheStreamSlotsArePerClient pins that one client address cannot
// hold more than its share of standing allocations.
func TestTheStreamSlotsArePerClient(t *testing.T) {
	resetStreamSlots(t)

	var releases []func()
	for range maxStreamsPerClient {
		release, ok := acquireStreamSlot(eventFor("203.0.113.1"))
		require.True(t, ok, "a slot under the ceiling must be granted")
		releases = append(releases, release)
	}

	if _, ok := acquireStreamSlot(eventFor("203.0.113.1")); ok {
		t.Fatal("a client over its ceiling must be refused")
	}

	// A different address has its own budget.
	other, ok := acquireStreamSlot(eventFor("203.0.113.2"))
	require.True(t, ok, "a different client must have its own budget")
	other()

	for _, release := range releases {
		release()
	}

	if total, _ := streamSlotCounts(); total != 0 {
		t.Fatalf("every slot must be released; got %d still held", total)
	}
}

// TestTheStreamSlotsHaveAGlobalCeiling pins that a distributed set of
// addresses cannot each take their own budget.
func TestTheStreamSlotsHaveAGlobalCeiling(t *testing.T) {
	resetStreamSlots(t)

	var releases []func()
	// Each address takes one slot, so the per-client ceiling is never
	// the one that refuses; only the global one can be.
	for i := range maxStreamsTotal {
		release, ok := acquireStreamSlot(eventFor("10.0.0." + itoa(i%256) + ":" + itoa(i)))
		if !ok {
			t.Fatalf("slot %d under the global ceiling must be granted", i)
		}
		releases = append(releases, release)
	}

	if _, ok := acquireStreamSlot(eventFor("10.9.9.9:1")); ok {
		t.Fatal("the global ceiling must refuse a stream beyond it")
	}

	for _, release := range releases {
		release()
	}
}

// TestAReleasedStreamSlotIsReusable pins that a client that closes its
// streams can open new ones — a bound that never releases is a hang.
func TestAReleasedStreamSlotIsReusable(t *testing.T) {
	resetStreamSlots(t)

	release, ok := acquireStreamSlot(eventFor("203.0.113.5"))
	require.True(t, ok)
	release()
	// A double release must not corrupt the counters.
	release()

	if total, clients := streamSlotCounts(); total != 0 || clients != 0 {
		t.Fatalf("a released slot must be fully reclaimed; got total=%d clients=%d", total, clients)
	}

	if _, ok := acquireStreamSlot(eventFor("203.0.113.5")); !ok {
		t.Fatal("a released slot must be reusable")
	}
}

// TestTheStreamSlotMapDoesNotGrow pins that the per-address map only
// holds addresses CURRENTLY holding a slot — otherwise an attacker
// cycling addresses grows it without limit.
func TestTheStreamSlotMapDoesNotGrow(t *testing.T) {
	resetStreamSlots(t)

	for i := range 500 {
		release, ok := acquireStreamSlot(eventFor("192.0.2." + itoa(i%256) + ":" + itoa(i)))
		require.True(t, ok)
		release()
	}

	if _, clients := streamSlotCounts(); clients != 0 {
		t.Fatalf("a released address must leave the map; got %d entries", clients)
	}
}

// resetStreamSlots clears the slot table so one test cannot leak into
// the next.
func resetStreamSlots(t *testing.T) {
	t.Helper()
	streams.mu.Lock()
	streams.total = 0
	streams.perAddr = map[string]int{}
	streams.mu.Unlock()
	t.Cleanup(func() {
		streams.mu.Lock()
		streams.total = 0
		streams.perAddr = map[string]int{}
		streams.mu.Unlock()
	})
}

// eventFor builds a request event whose client address is addr.
//
// `clientip.ClientIP` reads the event's request, so a bare event would
// resolve to nothing; this is the minimum a slot acquisition needs.
func eventFor(addr string) *core.RequestEvent {
	e := new(core.RequestEvent)
	req := httptest.NewRequest(http.MethodGet, "/memos/api/sse", nil)
	req.RemoteAddr = addr
	e.Request = req
	return e
}

// itoa renders an int for an address string.
func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
