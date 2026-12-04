package guard

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// # FORENSICS
//
// A bound that refuses a request tells an operator that something
// happened. It does not tell them WHO did it, and after an incident
// "the machine was unusable for an hour" is the only fact anyone has.
// The ledger below exists so the next one is answerable from the log
// stream alone.
//
// Two things are recorded:
//
//  1. **Every refusal**, with the address that caused it, the path,
//     and the bound that was hit. These go to the STDLIB logger
//     (`slog.Default()`) because that is the only logger that reaches
//     a host's log stream — PocketBase's `app.Logger()` writes into a
//     database table, so on Fly.io those lines would never appear in
//     `fly logs`.
//
//  2. **A rolling per-address tally**, so an operator can ask "who is
//     this" without grepping. The tally is bounded and fixed-size: it
//     counts refusals and bytes per address within a window and keeps
//     only the heaviest N, so an attacker cycling through a million
//     addresses cannot grow it.
//
// # WHAT IS NEVER RECORDED
//
// The address, the path (without its query string), the bound, the
// byte count and the status. Never a credential, never a body, never
// a query string — a query string carries share tokens and
// `?access_token=`, and it is exactly the kind of thing that ends up
// in a proxy log. `PathOf` strips the query for that reason.

// ledgerCapacity is how many distinct addresses the tally keeps. It is
// fixed so the ledger's own memory is bounded no matter what an
// attacker does — a forensics tool that can itself be exhausted is
// worse than none.
const ledgerCapacity = 512

// ledgerWindow is how long an address's counts stay attributable to
// it before the tally is rotated.
const ledgerWindow = 10 * time.Minute

// Offender is one address's activity within the current window.
type Offender struct {
	Address    string
	Requests   int64
	Refusals   int64
	Bytes      int64
	LastSeen   time.Time
	TopPath    string
	pathCounts map[string]int64
}

type ledger struct {
	mu        sync.Mutex
	window    time.Time
	entries   map[string]*Offender
	requests  atomic.Int64
	refusals  atomic.Int64
	bytesRead atomic.Int64
}

var global = &ledger{
	window:  time.Now(),
	entries: map[string]*Offender{},
}

func (l *ledger) entry(addr string) *Offender {
	if l.entries == nil {
		l.entries = map[string]*Offender{}
	}
	o, ok := l.entries[addr]
	if !ok {
		o = &Offender{Address: addr, pathCounts: map[string]int64{}}
		l.entries[addr] = o
		// Keep the map bounded: when it is full, drop the least
		// recently seen entry rather than growing. An attacker who
		// cycles addresses therefore evicts their own old entries, not
		// the operator's memory.
		if len(l.entries) > ledgerCapacity {
			l.evictOldestLocked()
		}
	}
	return o
}

func (l *ledger) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for key, o := range l.entries {
		if oldestKey == "" || o.LastSeen.Before(oldest) {
			oldestKey, oldest = key, o.LastSeen
		}
	}
	if oldestKey != "" {
		delete(l.entries, oldestKey)
	}
}

// rotateLocked clears the tally when the window has elapsed.
func (l *ledger) rotateLocked(now time.Time) {
	if now.Sub(l.window) < ledgerWindow {
		return
	}
	l.entries = map[string]*Offender{}
	l.window = now
}

// RecordRequest notes one served request for addr. It is cheap enough
// to call on every request: one mutex acquisition and two map
// operations, no allocation once the address is known.
func RecordRequest(addr, path string, bytesRead int64) {
	now := clock()
	global.requests.Add(1)
	if bytesRead > 0 {
		global.bytesRead.Add(bytesRead)
	}

	global.mu.Lock()
	defer global.mu.Unlock()
	global.rotateLocked(now)
	o := global.entry(addr)
	o.Requests++
	o.LastSeen = now
	if bytesRead > 0 {
		o.Bytes += bytesRead
	}
	notePath(o, path)
}

// RecordRefusal notes one refused request and writes the ledger line.
//
// The log line is the point of this function: it is the only record
// that survives the incident, and it names the address, the path and
// the bound so an operator can block or report without correlating
// anything else.
func RecordRefusal(addr, path, reason string, detail string) {
	now := clock()
	global.refusals.Add(1)

	global.mu.Lock()
	global.rotateLocked(now)
	o := global.entry(addr)
	o.Refusals++
	o.LastSeen = now
	notePath(o, path)
	snapshot := *o
	global.mu.Unlock()

	slog.Warn("guard: refused",
		"address", addr,
		"path", PathOf(path),
		"reason", reason,
		"detail", detail,
		"requests", snapshot.Requests,
		"refusals", snapshot.Refusals,
		"bytes", snapshot.Bytes,
	)
}

// notePath tracks the path an address hit most, so the tally can name
// what an attacker was after. The per-address path map is capped so a
// client that randomises its path cannot grow it either.
func notePath(o *Offender, path string) {
	if path == "" {
		return
	}
	p := PathOf(path)
	if _, known := o.pathCounts[p]; !known && len(o.pathCounts) >= 32 {
		return
	}
	o.pathCounts[p]++
	if o.TopPath == "" || o.pathCounts[p] > o.pathCounts[o.TopPath] {
		o.TopPath = p
	}
}

// PathOf reduces a request path to something safe to log: the path
// with any query string and fragment removed, and with a length cap.
//
// The query string is dropped because it carries credentials
// (`?access_token=`, `?share_token=`), and a path is capped because an
// attacker can otherwise write an arbitrarily long line into the log
// stream — log volume is itself a resource.
func PathOf(path string) string {
	for i := 0; i < len(path); i++ {
		if path[i] == '?' || path[i] == '#' {
			path = path[:i]
			break
		}
	}
	const maxLen = 256
	if len(path) > maxLen {
		return path[:maxLen] + "…"
	}
	return path
}

// Snapshot is a point-in-time view of the ledger, for the operator
// surface and for an incident report.
type Snapshot struct {
	WindowStart time.Time
	Requests    int64
	Refusals    int64
	BytesRead   int64
	InFlight    int64
	Clients     int
	Top         []Offender
}

// Take returns the current ledger state with the heaviest addresses
// first, ordered by refusals then by bytes. At most `limit` entries
// are returned.
func Take(limit int) Snapshot {
	global.mu.Lock()
	defer global.mu.Unlock()

	s := Snapshot{
		WindowStart: global.window,
		Requests:    global.requests.Load(),
		Refusals:    global.refusals.Load(),
		BytesRead:   global.bytesRead.Load(),
	}
	total, clients := Stats()
	s.InFlight, s.Clients = total, clients

	top := make([]Offender, 0, len(global.entries))
	for _, o := range global.entries {
		copied := *o
		copied.pathCounts = nil
		top = append(top, copied)
	}
	slices.SortFunc(top, func(a, b Offender) int {
		// Heaviest first: refusals, then bytes, then requests.
		if a.Refusals != b.Refusals {
			return cmp.Compare(b.Refusals, a.Refusals)
		}
		if a.Bytes != b.Bytes {
			return cmp.Compare(b.Bytes, a.Bytes)
		}
		return cmp.Compare(b.Requests, a.Requests)
	})
	if limit > 0 && len(top) > limit {
		top = top[:limit]
	}
	s.Top = top
	return s
}

// Report renders the ledger as one log line per heavy address. An
// operator calls this (through the admin surface, or from a periodic
// heartbeat) to get an attribution summary in the log stream.
func Report(limit int) {
	s := Take(limit)
	slog.Info("guard: ledger",
		"window_start", s.WindowStart.UTC().Format(time.RFC3339),
		"requests", s.Requests,
		"refusals", s.Refusals,
		"bytes_read", s.BytesRead,
		"in_flight", s.InFlight,
		"clients", s.Clients,
	)
	for _, o := range s.Top {
		slog.Info("guard: offender",
			"address", o.Address,
			"requests", o.Requests,
			"refusals", o.Refusals,
			"bytes", o.Bytes,
			"top_path", o.TopPath,
			"last_seen", o.LastSeen.UTC().Format(time.RFC3339),
		)
	}
}

// ResetLedger clears the tally. It exists for tests and for an operator
// who wants a clean window after acting on a report.
func ResetLedger() {
	global.mu.Lock()
	defer global.mu.Unlock()
	global.entries = map[string]*Offender{}
	global.window = time.Now()
	global.requests.Store(0)
	global.refusals.Store(0)
	global.bytesRead.Store(0)
}

// describe renders a byte count for a log line.
func describe(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}
