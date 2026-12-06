package guard

import (
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// ReadBody reads a request body into memory under a hard byte ceiling.
//
// This is the ONE way a riff handler should buffer a body. Several
// handlers call `io.ReadAll(e.Request.Body)` directly, which is
// bounded only by PocketBase's global 32 MiB `BodyLimit`; that ceiling
// is a sensible default for a framework and a fatal one for a 256 MB
// machine, because N concurrent handlers each holding 32 MiB is an OOM
// kill — and an OOM kill produces no log line at all, which is exactly
// why a resource-exhaustion incident looks like "the machine became
// unusable" rather than "these requests failed".
//
// The ceiling is enforced two ways. A declared `Content-Length` above
// the limit is refused BEFORE a byte is read, so a large upload costs
// nothing. A body that lies about its length (or uses chunked
// encoding) is cut off at `limit+1` bytes by the reader, so the
// allocation can never exceed the bound by more than one byte.
func ReadBody(r *http.Request, limit int64) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = MaxBodyBytes()
	}

	// A declared length above the ceiling is refused without reading:
	// the cheapest possible refusal, and it means a 1 GB body costs a
	// header parse.
	if r.ContentLength > limit {
		return nil, ErrBodyTooLarge
	}

	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrBodyTooLarge
	}
	return data, nil
}

// ReadBodyDefault reads a body under the JSON ceiling in force.
func ReadBodyDefault(r *http.Request) ([]byte, error) {
	return ReadBody(r, MaxBodyBytes())
}

// WrapBody replaces a request's body with a bounded reader so that a
// handler which streams (rather than buffering) still cannot be made
// to read an unbounded amount. `http.MaxBytesReader` is not used
// because it also writes a 413 to the response and closes the
// connection, which several of riff's handlers do not want: they
// prefer to answer the refusal themselves so the body shape matches
// the surface's own error envelope.
//
// A body over the ceiling surfaces as [ErrBodyTooLarge] from Read, so
// a streaming handler can distinguish "the client sent too much" from
// "the network failed".
//
// # THE WRAPPER MUST FORWARD `Reread()`
//
// This is load-bearing and it was broken for the whole life of the guard.
//
// PocketBase reads a request body TWICE: the handler binds it, and then
// `RequestInfo` binds it again to build the `@request.*` filter context. The
// router makes that possible by wrapping the body in a `RereadableReadCloser`,
// whose `Reread()` rewinds it — and whose `Reread()` the framework calls after
// decoding.
//
// `boundedBody` EMBEDDED `io.ReadCloser`, so it did not have a `Reread()` method
// of its own: the wrapped reader's method was HIDDEN, and the framework's
// `e.Request.Body.(Rereader)` type assertion failed. The body was therefore
// never rewound, and the second read got `io.EOF`.
//
// `io.EOF` is a plain error, and PocketBase's router renders a plain error as
//
//	{"data":{},"message":"Something went wrong while processing your request.","status":400}
//
// with NO log line (tools/router/router.go::ErrorHandler writes the response and
// returns). So the guard broke every request whose body is read twice, and the
// only symptom was a generic 400 with nothing in the log to explain it.
//
// The superuser login was the visible case:
//
//	POST /api/collections/_superusers/auth-with-password
//	400 {"data":{},"message":"Something went wrong while processing your request.","status":400}
//
// which reads as "the administrator's password is wrong" and is not.
func WrapBody(r *http.Request, limit int64) {
	if r == nil || r.Body == nil {
		return
	}
	if limit <= 0 {
		limit = MaxBodyBytes()
	}
	r.Body = &boundedBody{ReadCloser: r.Body, remaining: limit}
}

// boundedBody is an io.ReadCloser that refuses to read past its
// ceiling. It is deliberately simple: one counter, no buffering, no
// timeout machinery — the server's ReadTimeout is what bounds a slow
// reader, and this bounds a FAST one.
type boundedBody struct {
	io.ReadCloser
	remaining int64
	sticky    error
}

// Reread forwards the wrapped reader's rewind, if it has one.
//
// The method is defined on the wrapper unconditionally, so the wrapper always
// satisfies the framework's `Rereader` interface. When the wrapped reader cannot
// rewind, the call is a no-op — which is exactly what the framework does with a
// body that was never rereadable in the first place.
//
// The ceiling is NOT reset on a rewind: the limit bounds the bytes read from
// the wire, and a rewind replays the SAME bytes rather than fetching new ones,
// so the counter is already spent and resetting it would let a body be read
// twice past the ceiling.
func (b *boundedBody) Reread() {
	if rereader, ok := b.ReadCloser.(interface{ Reread() }); ok {
		rereader.Reread()
	}
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.sticky != nil {
		return 0, b.sticky
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		b.sticky = ErrBodyTooLarge
		return 0, b.sticky
	}
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	if b.remaining < 0 {
		b.sticky = ErrBodyTooLarge
		return n, b.sticky
	}
	return n, err
}

// IsBodyTooLarge reports whether err is the body-size sentinel.
func IsBodyTooLarge(err error) bool { return errors.Is(err, ErrBodyTooLarge) }

// SingleFlight collapses concurrent calls for the same key into one
// execution, so a stampede of identical requests costs one unit of
// work instead of N.
//
// It exists for the expensive read paths: a thumbnail decode is a
// multi-hundred-megabyte allocation, and a feed of images that all ask
// for the same uncached thumbnail would otherwise decode it once per
// concurrent request. That is the difference between a cache miss
// costing 200 MB once and costing 200 MB × concurrency.
type SingleFlight struct {
	mu    sync.Mutex
	calls map[string]*flightCall
}

type flightCall struct {
	wg  sync.WaitGroup
	val []byte
	err error
}

// NewSingleFlight builds an empty group.
func NewSingleFlight() *SingleFlight {
	return &SingleFlight{calls: map[string]*flightCall{}}
}

// Do runs fn for key, or waits for an in-flight call for the same key
// and returns its result. fn is called at most once per concurrent
// batch.
func (g *SingleFlight) Do(key string, fn func() ([]byte, error)) ([]byte, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = map[string]*flightCall{}
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err
	}
	c := &flightCall{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	c.val, c.err = fn()
	c.wg.Done()

	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()

	return c.val, c.err
}

// clock exists so a test can drive the forensic ledger's window
// without sleeping.
var clock = time.Now
