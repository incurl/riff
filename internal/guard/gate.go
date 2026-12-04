package guard

import (
	"net/http"
	"time"
)

// Decision is the answer to "may this request proceed".
type Decision struct {
	// Allowed is false when a bound refused the request.
	Allowed bool
	// Status is the HTTP status to answer a refusal with.
	Status int
	// Reason is a stable machine-readable token naming the bound that
	// refused ("body_too_large", "too_many_in_flight"). It is what
	// appears in the ledger, so it must not contain a value.
	Reason string
	// Detail is a human-readable size/count for the log line.
	Detail string
	// Address is the resolved client address the decision is
	// attributed to.
	Address string
	// Limit is the body ceiling that applies to this path.
	Limit int64
	// release returns the in-flight slot. It is non-nil only when
	// Allowed is true, and must be called exactly once.
	release func()
}

// Release returns the in-flight slot. It is safe to call on a refused
// decision (it is a no-op there), so a caller can `defer d.Release()`
// without branching.
//
// The release closure is itself idempotent (a sync.Once), so no state
// has to be cleared on the receiver — which is a value, and assigning to
// it would silently do nothing.
func (d Decision) Release() {
	if d.release != nil {
		d.release()
	}
}

// Gate applies every bound in this package to one request.
//
// It is deliberately transport-agnostic: it takes the three facts a
// bound needs (the peer address, the headers, and the path) and
// returns a Decision. That keeps `internal/guard` free of any
// PocketBase type, so the four surfaces that need it can each adapt
// it to their own request shape — and so the whole thing is testable
// without an HTTP server.
//
// The body is NOT read here; the caller wraps it (see [WrapBody]) or
// reads it (see [ReadBody]) under the ceiling this returns.
func Gate(remoteAddr string, header http.Header, path string, contentLength int64) Decision {
	addr := ClientOf(remoteAddr, header)
	limit := BodyLimitFor(path)

	// Body ceiling, checked against the DECLARED length first: a
	// client that announces a 1 GB body is refused without a single
	// byte being read, which is the cheapest possible refusal for the
	// most common attack shape.
	if contentLength > limit {
		RecordRefusal(addr, path, "body_too_large",
			"declared "+describe(contentLength)+" over "+describe(limit))
		return Decision{
			Allowed: false,
			Status:  http.StatusRequestEntityTooLarge,
			Reason:  "body_too_large",
			Detail:  "declared " + describe(contentLength) + " over " + describe(limit),
			Address: addr,
			Limit:   limit,
		}
	}

	// Concurrency ceiling. This is the bound that stops a slow-request
	// flood: each in-flight request holds a goroutine, a socket and its
	// read buffers, so an attacker who opens many slow requests
	// occupies the machine even at a low request rate.
	release, ok := Acquire(addr)
	if !ok {
		total, clients := Stats()
		detail := "in_flight=" + itoa(total) + " clients=" + itoa(int64(clients))
		RecordRefusal(addr, path, "too_many_in_flight", detail)
		return Decision{
			Allowed: false,
			Status:  http.StatusTooManyRequests,
			Reason:  "too_many_in_flight",
			Detail:  detail,
			Address: addr,
			Limit:   limit,
		}
	}

	RecordRequest(addr, path, contentLength)
	return Decision{
		Allowed: true,
		Address: addr,
		Limit:   limit,
		release: release,
	}
}

// BodyLimitFor picks the ceiling for a path: the upload ceiling for
// the routes that legitimately carry a file, the JSON ceiling for
// everything else.
//
// The upload routes are matched by the shape of their path rather than
// by a per-route registration, because the set of them is spread
// across four packages and a route added later should be covered by
// default rather than needing to remember to opt in. Over-matching
// costs only a larger (still bounded) ceiling; under-matching would
// 413 a legitimate upload, so the list errs wide.
func BodyLimitFor(path string) int64 {
	for _, prefix := range uploadPathPrefixes {
		if len(path) >= len(prefix) && path[:len(prefix)] == prefix {
			return MaxUploadBytes()
		}
	}
	return MaxBodyBytes()
}

// uploadPathPrefixes are the path prefixes that may legitimately carry
// a file body.
var uploadPathPrefixes = []string{
	"/api/po33/devices/",    // device sketch upload (multipart)
	"/api/v1/resource/",     // V0 resource upload / delete
	"/memos/api/v1/blob/",   // upstream blob surface
	"/file/",                // file surface
	"/o/r/",                 // V0 resource URL
	"/forum/api/fof/upload", // forum attachments
	"/forum/avatars/",       // forum avatar
	"/wiki/api/branding/",   // wiki branding images
	"/wiki/api/user/avatar",
	"/bark/", // bark push payloads
	"/mcp",   // MCP tool calls (upload chunks)
}

// StartHeartbeat logs a ledger summary on an interval so an operator
// has periodic attribution in the log stream without having to ask for
// it. It returns a stop function.
//
// The interval is deliberately long: this is a low-volume instance and
// a heartbeat every few seconds would be log noise that costs more
// than it reports. It also stays silent while nothing is happening.
func StartHeartbeat(interval time.Duration, topN int) (stop func()) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	done := make(chan struct{})
	var once bool
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if s := Take(0); s.Refusals > 0 || s.InFlight > 0 {
					Report(topN)
				}
			}
		}
	}()
	return func() {
		if !once {
			once = true
			close(done)
		}
	}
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
