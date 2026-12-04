// Package guard holds the resource bounds that protect a small
// single-machine deployment (a 256 MB cgroup with one shared CPU)
// from a resource-exhaustion attack, plus the forensic ledger that
// tells an operator WHO caused one.
//
// # WHY THIS PACKAGE EXISTS
//
// riff already ships two rate limiters (`internal/ratelimit` for
// riff's own surfaces and PocketBase's built-in one, wired by
// `pb/proxy`). Both are OPT-IN, both key on a client address, and
// neither bounds the two things that actually take a small machine
// down:
//
//  1. **MEMORY.** A request body is buffered whole by several
//     handlers. A handful of concurrent multi-megabyte bodies on a
//     256 MB cgroup is an OOM kill, and an OOM kill is indistinguishable
//     from "the machine is unusable" — there is no 500 to log, the
//     process simply disappears.
//  2. **CONCURRENCY.** A slow client that never finishes sending a
//     body holds a goroutine, a connection and its read buffers
//     forever. Nothing in the stack bounded that: the server had no
//     read timeout at all.
//
// A rate limiter answers "how OFTEN may this caller ask"; neither of
// those is a rate. This package answers "how MUCH may this caller be
// holding at once" and "how LONG may a request take", which is the
// question a memory-exhaustion attack asks. The two are complementary:
// a limiter caps the arrival rate, a guard caps the standing
// footprint, and a machine needs both.
//
// # ALWAYS ON
//
// Unlike `RIFF_RATE_LIMIT`, nothing here is opt-in. A bound that an
// operator has to remember to turn on is a bound that is off on the
// day it is needed, and the incident this package was written for
// happened on an instance where every opt-in knob was off. Every
// number below is a ceiling that ordinary traffic never reaches;
// each one can be raised by an operator who has a reason.
//
// # THE LEDGER
//
// Bounds stop an attack; they do not explain one. Every refusal and
// every anomalous request is written to the STDLIB logger
// (`slog.Default()`), which is the only logger that reaches the
// host's log stream — PocketBase's own `app.Logger()` writes into a
// database table, so on Fly.io those lines would be invisible in
// `fly logs`. The ledger records the resolved client address, the
// path, the bound that was hit and the size involved, and it
// deliberately never records a credential, a body or a query string.
//
// # LAYERING
//
// `internal/` packages import nothing from this module, so this one
// depends only on the standard library and PocketBase's `core`
// types, which every surface already has.
package guard

import (
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Bounds are the operator-tunable ceilings. Zero means "use the
// default", so a zero-valued Bounds is the shipped configuration and
// a partial override is possible.
type Bounds struct {
	// MaxBodyBytes is the largest request body any riff handler will
	// buffer. PocketBase's own global `BodyLimit` is 32 MiB, which is
	// far more than any JSON endpoint needs and more than a 256 MB
	// machine can survive a few of.
	MaxBodyBytes int64

	// MaxBodyBytesUpload is the ceiling for the routes that legitimately
	// carry a file (a multipart upload, an inline attachment). It is
	// separate from MaxBodyBytes because the point is not to forbid
	// large uploads, it is to stop them being buffered in memory.
	MaxBodyBytesUpload int64

	// ReadHeaderTimeout bounds how long a client may take to send its
	// request headers. This is the slowloris defence: without it a
	// client can open a connection and dribble a header forever, and
	// each such connection costs a goroutine and its buffers.
	ReadHeaderTimeout time.Duration

	// ReadTimeout bounds the whole request read, headers plus body.
	// It must be generous enough for a legitimate slow upload.
	ReadTimeout time.Duration

	// IdleTimeout bounds how long a keep-alive connection may sit
	// idle between requests.
	IdleTimeout time.Duration

	// MaxInFlightPerClient caps the number of requests one client
	// address may have in flight at once. A client that opens 200
	// slow requests occupies 200 slots; this caps it at a number a
	// real browser would not reach.
	MaxInFlightPerClient int

	// MaxInFlightTotal caps the number of requests in flight across
	// every client, so a distributed flood cannot exceed the machine's
	// capacity even when no single address stands out.
	MaxInFlightTotal int

	// BodyReadTimeout bounds how long a handler may spend reading a
	// request body, applied by the body reader rather than the server
	// (a long-lived stream legitimately outlives ReadTimeout).
	BodyReadTimeout time.Duration
}

// Defaults are the shipped ceilings. They are sized for a single
// shared CPU with 256 MB of RAM, and every one is far above what
// ordinary traffic produces.
func Defaults() Bounds {
	return Bounds{
		// 1 MiB of JSON is an enormous memo body (the SPA's editor
		// caps far below it) and a filter is bounded at 8 KiB.
		MaxBodyBytes: 1 << 20,
		// A blob is capped at 32 MiB by the collection's FileField;
		// 40 MiB leaves room for multipart framing without letting a
		// body grow past what the machine can hold.
		MaxBodyBytesUpload: 40 << 20,
		ReadHeaderTimeout:  10 * time.Second,
		ReadTimeout:        5 * time.Minute,
		IdleTimeout:        2 * time.Minute,
		// A browser opens ~6 connections per origin; a user with two
		// tabs and a device poll is under 12. 32 is generous.
		MaxInFlightPerClient: 32,
		// Fly's own concurrency limit for this app is 250/300, so a
		// cap below that means riff sheds load before the platform
		// starts queueing it.
		MaxInFlightTotal: 120,
		BodyReadTimeout:  2 * time.Minute,
	}
}

// FromEnv returns the shipped defaults with any operator override
// applied. Every knob is an environment variable so a deployment can
// tune it without a rebuild.
//
//	RIFF_GUARD_MAX_BODY_BYTES        JSON body ceiling
//	RIFF_GUARD_MAX_UPLOAD_BYTES      upload body ceiling
//	RIFF_GUARD_READ_HEADER_TIMEOUT   seconds
//	RIFF_GUARD_READ_TIMEOUT          seconds
//	RIFF_GUARD_IDLE_TIMEOUT          seconds
//	RIFF_GUARD_MAX_INFLIGHT_CLIENT   per-client concurrency
//	RIFF_GUARD_MAX_INFLIGHT_TOTAL    global concurrency
//
// A malformed value is IGNORED and the default is kept, because a
// typo in a hardening knob must not silently disable the bound —
// which is what parsing it as zero would do.
func FromEnv() Bounds {
	b := Defaults()
	if v, ok := envInt64("RIFF_GUARD_MAX_BODY_BYTES"); ok {
		b.MaxBodyBytes = v
	}
	if v, ok := envInt64("RIFF_GUARD_MAX_UPLOAD_BYTES"); ok {
		b.MaxBodyBytesUpload = v
	}
	if v, ok := envSeconds("RIFF_GUARD_READ_HEADER_TIMEOUT"); ok {
		b.ReadHeaderTimeout = v
	}
	if v, ok := envSeconds("RIFF_GUARD_READ_TIMEOUT"); ok {
		b.ReadTimeout = v
	}
	if v, ok := envSeconds("RIFF_GUARD_IDLE_TIMEOUT"); ok {
		b.IdleTimeout = v
	}
	if v, ok := envInt64("RIFF_GUARD_MAX_INFLIGHT_CLIENT"); ok {
		b.MaxInFlightPerClient = int(v)
	}
	if v, ok := envInt64("RIFF_GUARD_MAX_INFLIGHT_TOTAL"); ok {
		b.MaxInFlightTotal = int(v)
	}
	return b
}

func envInt64(name string) (int64, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		slog.Warn("guard: ignoring an invalid bound", "name", name, "value", raw)
		return 0, false
	}
	return v, true
}

func envSeconds(name string) (time.Duration, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		slog.Warn("guard: ignoring an invalid timeout", "name", name, "value", raw)
		return 0, false
	}
	return time.Duration(v) * time.Second, true
}

// The active bounds. A package-level value rather than a parameter
// because the handlers that need a body cap are spread across four
// packages (`pb/api`, `pb/connect`, `pb/flarum`, `pb/leafwiki`) and
// threading a struct through every one of them would be a large diff
// for no benefit: the bounds are process-wide by nature.
//
// Set once at startup by Configure, before the listener is bound.
var (
	activeMu sync.RWMutex
	active   = Defaults()
)

// Configure installs the active bounds. It is idempotent and safe to
// call more than once (a test may reconfigure), and it returns the
// configuration that is now in force so a caller can log it.
func Configure(b Bounds) Bounds {
	d := Defaults()
	if b.MaxBodyBytes <= 0 {
		b.MaxBodyBytes = d.MaxBodyBytes
	}
	if b.MaxBodyBytesUpload <= 0 {
		b.MaxBodyBytesUpload = d.MaxBodyBytesUpload
	}
	if b.ReadHeaderTimeout <= 0 {
		b.ReadHeaderTimeout = d.ReadHeaderTimeout
	}
	if b.ReadTimeout <= 0 {
		b.ReadTimeout = d.ReadTimeout
	}
	if b.IdleTimeout <= 0 {
		b.IdleTimeout = d.IdleTimeout
	}
	if b.MaxInFlightPerClient <= 0 {
		b.MaxInFlightPerClient = d.MaxInFlightPerClient
	}
	if b.MaxInFlightTotal <= 0 {
		b.MaxInFlightTotal = d.MaxInFlightTotal
	}
	if b.BodyReadTimeout <= 0 {
		b.BodyReadTimeout = d.BodyReadTimeout
	}

	activeMu.Lock()
	active = b
	activeMu.Unlock()
	return b
}

// Active returns the bounds currently in force.
func Active() Bounds {
	activeMu.RLock()
	defer activeMu.RUnlock()
	return active
}

// MaxBodyBytes is the JSON body ceiling in force.
func MaxBodyBytes() int64 { return Active().MaxBodyBytes }

// MaxUploadBytes is the upload body ceiling in force.
func MaxUploadBytes() int64 { return Active().MaxBodyBytesUpload }

// inFlight tracks the number of requests in flight, globally and per
// client address, and is the data behind the concurrency bound.
//
// The per-client map is bounded: an address is only inserted while it
// holds a slot, and it is removed when the last one is released, so
// the map cannot grow with the number of distinct addresses an
// attacker cycles through — the thing a naive "count every address
// ever seen" map does.
type inFlight struct {
	mu      sync.Mutex
	total   atomic.Int64
	perAddr map[string]int
}

var flights = &inFlight{perAddr: map[string]int{}}

// ErrTooManyRequests reports that a concurrency ceiling was reached.
// It is a sentinel so a caller can distinguish this refusal from a
// body-size refusal.
var ErrTooManyRequests = errTooManyRequests{}

type errTooManyRequests struct{}

func (errTooManyRequests) Error() string { return "guard: too many requests in flight" }

// ErrBodyTooLarge reports that a request body exceeded its ceiling.
var ErrBodyTooLarge = errBodyTooLarge{}

type errBodyTooLarge struct{}

func (errBodyTooLarge) Error() string { return "guard: request body too large" }

// Acquire reserves one in-flight slot for addr. It returns a release
// function and whether the request may proceed.
//
// The total bound is checked first and the per-client bound second, so
// a single address cannot consume the whole global budget before its
// own limit applies.
func Acquire(addr string) (release func(), ok bool) {
	b := Active()

	// Global ceiling.
	if b.MaxInFlightTotal > 0 && flights.total.Add(1) > int64(b.MaxInFlightTotal) {
		flights.total.Add(-1)
		return nil, false
	}

	// Per-client ceiling.
	if b.MaxInFlightPerClient > 0 && addr != "" {
		flights.mu.Lock()
		if flights.perAddr[addr] >= b.MaxInFlightPerClient {
			flights.mu.Unlock()
			flights.total.Add(-1)
			return nil, false
		}
		flights.perAddr[addr]++
		flights.mu.Unlock()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			flights.total.Add(-1)
			if addr == "" {
				return
			}
			flights.mu.Lock()
			if n := flights.perAddr[addr]; n <= 1 {
				delete(flights.perAddr, addr)
			} else {
				flights.perAddr[addr] = n - 1
			}
			flights.mu.Unlock()
		})
	}, true
}

// Stats reports the current in-flight counts, for the operator
// surface and for a forensic snapshot.
func Stats() (total int64, clients int) {
	flights.mu.Lock()
	clients = len(flights.perAddr)
	flights.mu.Unlock()
	return flights.total.Load(), clients
}

// ClientOf returns the client address to attribute a request to.
//
// The address is taken from the connection peer by default. A
// forwarding header is read ONLY when the operator has declared the
// peer a trusted proxy through `RIFF_TRUSTED_PROXIES`, using the same
// right-to-left walk every other riff surface uses (see
// `internal/clientip`). This package does not depend on that one to
// avoid an import cycle in the layering, but the RULE is identical and
// is stated here so the two cannot drift in spirit: a client must
// never be able to choose its own bucket by sending a header.
//
// `trusted` is the list of trusted-proxy entries; an empty list means
// the shipped default of "private" (loopback and RFC 1918), which is
// what a reverse proxy on the same host or container network is.
func ClientOf(remoteAddr string, header http.Header) string {
	peer := hostOf(remoteAddr)
	if peer == "" {
		return strings.TrimSpace(remoteAddr)
	}
	if !isTrustedProxy(peer) {
		return peer
	}

	entries := make([]string, 0, 4)
	for _, value := range header.Values("X-Forwarded-For") {
		for entry := range strings.SplitSeq(value, ",") {
			if entry = strings.TrimSpace(entry); entry != "" {
				entries = append(entries, entry)
			}
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		candidate := hostOf(entries[i])
		if candidate == "" {
			// A malformed entry ends the walk: nothing to its left
			// can be trusted.
			break
		}
		if !isTrustedProxy(candidate) {
			return candidate
		}
	}
	return peer
}

// hostOf strips the port from a "host:port" address and normalises
// an IPv6 literal. It returns "" when the value is not an address.
func hostOf(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	ip := net.ParseIP(strings.Trim(value, "[]"))
	if ip == nil {
		return ""
	}
	return ip.String()
}

// trustedNetworks is the parsed form of the operator's trusted-proxy
// configuration. It is built once by SetTrustedProxies.
var (
	trustedMu       sync.RWMutex
	trustedNetworks []*net.IPNet
)

// SetTrustedProxies installs the peers whose forwarding headers may
// identify the client. The accepted spellings mirror
// `internal/clientip`: a CIDR, a bare address, "private", or "none".
//
// An unparseable entry is logged and ignored rather than trusted,
// because a mistyped allow-list entry must not widen the set.
func SetTrustedProxies(values []string) {
	entries := make([]string, 0, len(values))
	for _, value := range values {
		for entry := range strings.SplitSeq(value, ",") {
			if entry = strings.TrimSpace(entry); entry != "" {
				entries = append(entries, entry)
			}
		}
	}
	if len(entries) == 0 {
		entries = []string{"private"}
	}

	var networks []*net.IPNet
	for _, entry := range entries {
		switch strings.ToLower(entry) {
		case "private":
			networks = append(networks, privateNetworks()...)
		case "none":
			// Trust nothing; other entries still apply if listed.
		default:
			if _, network, err := net.ParseCIDR(entry); err == nil {
				networks = append(networks, network)
				continue
			}
			if ip := net.ParseIP(entry); ip != nil {
				bits := 32
				if ip.To4() == nil {
					bits = 128
				}
				networks = append(networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
				continue
			}
			slog.Warn("guard: ignoring an invalid trusted-proxy entry", "value", entry)
		}
	}

	trustedMu.Lock()
	trustedNetworks = networks
	trustedMu.Unlock()
}

// privateNetworks returns the loopback, RFC 1918, link-local and
// unique-local ranges — the peers a reverse proxy on the same host or
// container network presents.
func privateNetworks() []*net.IPNet {
	cidrs := []string{
		"127.0.0.0/8", "::1/128",
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
		"169.254.0.0/16", "fc00::/7", "fe80::/10",
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		if _, network, err := net.ParseCIDR(cidr); err == nil {
			out = append(out, network)
		}
	}
	return out
}

func isTrustedProxy(addr string) bool {
	ip := net.ParseIP(addr)
	if ip == nil {
		return false
	}
	trustedMu.RLock()
	defer trustedMu.RUnlock()
	for _, network := range trustedNetworks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
