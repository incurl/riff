package api

import (
	"sync"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/internal/clientip"
)

// # STREAM SLOTS
//
// An SSE connection is not a request that finishes; it is a standing
// allocation. For as long as a caller holds one open it costs:
//
//   - a goroutine parked on a `select`,
//   - a socket and its read/write buffers,
//   - a broker client with its own channel and subscription map.
//
// Nothing in the request path bounds how many of those exist, and a
// request that never returns never releases an in-flight slot either —
// so a caller who opens many streams occupies the machine indefinitely
// at a request rate of almost zero. That is the shape of the incident
// this file addresses: no flood in the logs, no error anywhere, and a
// machine that stops answering.
//
// The slots below bound it per client address and globally. Both SSE
// handlers share them, so a caller cannot get a fresh budget by
// switching from the V0 stream to the SPA's.

const (
	// maxStreamsPerClient is how many concurrent event streams one
	// client address may hold. A browser tab opens one; a user with
	// several tabs and a reconnect in flight is well under this.
	maxStreamsPerClient = 8

	// maxStreamsTotal caps the streams across every caller, so a
	// distributed set of addresses cannot each take their own budget.
	// It is deliberately modest: each stream is a permanent goroutine,
	// and a low-volume instance does not need more.
	maxStreamsTotal = 128
)

type streamSlots struct {
	mu      sync.Mutex
	total   int
	perAddr map[string]int
}

var streams = &streamSlots{perAddr: map[string]int{}}

// acquireStreamSlot reserves a stream slot for the request's client
// address. It returns a release function and whether the stream may
// open.
//
// The address is the ONE resolver's answer (`internal/clientip`), so a
// client behind a proxy is counted under its real address and a client
// that sends its own `X-Forwarded-For` cannot choose its bucket.
func acquireStreamSlot(e *core.RequestEvent) (func(), bool) {
	addr := clientip.ClientIP(e)

	streams.mu.Lock()
	defer streams.mu.Unlock()

	if streams.total >= maxStreamsTotal {
		return nil, false
	}
	if addr != "" && streams.perAddr[addr] >= maxStreamsPerClient {
		return nil, false
	}

	streams.total++
	if addr != "" {
		streams.perAddr[addr]++
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			streams.mu.Lock()
			defer streams.mu.Unlock()
			streams.total--
			if addr == "" {
				return
			}
			if n := streams.perAddr[addr]; n <= 1 {
				// The entry is removed when the last slot is released, so
				// the map cannot grow with the number of distinct
				// addresses an attacker cycles through.
				delete(streams.perAddr, addr)
			} else {
				streams.perAddr[addr] = n - 1
			}
		})
	}, true
}

// streamSlotCounts reports the current stream counts, for a test that
// pins the bound and for an operator snapshot.
func streamSlotCounts() (total int, clients int) {
	streams.mu.Lock()
	defer streams.mu.Unlock()
	return streams.total, len(streams.perAddr)
}
