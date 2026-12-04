package guard

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// reset restores the shipped defaults and clears the ledger and the
// in-flight table, so one test cannot leak state into the next.
func reset(t *testing.T) {
	t.Helper()
	Configure(Defaults())
	SetTrustedProxies(nil)
	ResetLedger()
	flights.mu.Lock()
	flights.perAddr = map[string]int{}
	flights.total.Store(0)
	flights.mu.Unlock()
}

// TestReadBody_RefusesABodyOverTheCeiling is the core assertion: a body
// larger than the ceiling is refused, and the refusal does not depend on
// the client having declared its length.
func TestReadBody_RefusesABodyOverTheCeiling(t *testing.T) {
	reset(t)

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("hello"))
	req.ContentLength = -1 // unknown / chunked

	if _, err := ReadBody(req, 4); !IsBodyTooLarge(err) {
		t.Fatalf("a body over the ceiling must be refused; got err=%v", err)
	}
}

// TestReadBody_RefusesADeclaredOversizeBodyWithoutReading pins the
// cheapest refusal: a declared Content-Length above the ceiling is
// refused before a single byte is read.
func TestReadBody_RefusesADeclaredOversizeBodyWithoutReading(t *testing.T) {
	reset(t)

	// A reader that records whether it was read at all.
	read := false
	body := readerFunc(func(_ []byte) (int, error) {
		read = true
		return 0, io.EOF
	})
	req := httptest.NewRequest(http.MethodPost, "/x", body)
	req.ContentLength = 1 << 40

	if _, err := ReadBody(req, 1024); !IsBodyTooLarge(err) {
		t.Fatalf("a declared oversize body must be refused; got err=%v", err)
	}
	if read {
		t.Fatal("a declared oversize body must be refused WITHOUT reading it")
	}
}

// TestReadBody_AllowsABodyAtTheCeiling pins the boundary: exactly the
// ceiling is allowed, one byte more is not.
func TestReadBody_AllowsABodyAtTheCeiling(t *testing.T) {
	reset(t)

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("abcd"))
	req.ContentLength = -1

	if _, err := ReadBody(req, 4); err != nil {
		t.Fatalf("a body exactly at the ceiling must be allowed; got %v", err)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("abcde"))
	req2.ContentLength = -1
	if _, err := ReadBody(req2, 4); !IsBodyTooLarge(err) {
		t.Fatalf("one byte over the ceiling must be refused; got %v", err)
	}
}

// TestWrapBody_BoundsAStreamingReader pins that a handler which streams
// rather than buffers still cannot be made to read an unbounded amount.
func TestWrapBody_BoundsAStreamingReader(t *testing.T) {
	reset(t)

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(strings.Repeat("a", 100)))
	WrapBody(req, 10)

	if _, err := io.ReadAll(req.Body); !IsBodyTooLarge(err) {
		t.Fatalf("a wrapped body must refuse to read past the ceiling; got %v", err)
	}
}

// TestWrapBody_AllowsReadingUnderTheCeiling pins that the wrapper does
// not break an ordinary read.
func TestWrapBody_AllowsReadingUnderTheCeiling(t *testing.T) {
	reset(t)

	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("hello"))
	WrapBody(req, 1024)

	got, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("a body under the ceiling must read cleanly; got %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("the wrapper must not alter the bytes; got %q", got)
	}
}

// TestAcquire_EnforcesThePerClientCeiling is the concurrency bound: one
// address cannot hold more than its share of slots.
func TestAcquire_EnforcesThePerClientCeiling(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxInFlightPerClient: 2, MaxInFlightTotal: 100})

	r1, ok := Acquire("203.0.113.1")
	if !ok {
		t.Fatal("the first slot must be granted")
	}
	r2, ok := Acquire("203.0.113.1")
	if !ok {
		t.Fatal("the second slot must be granted")
	}
	if _, ok := Acquire("203.0.113.1"); ok {
		t.Fatal("the third slot for one client must be refused")
	}

	// A different address has its own budget.
	if _, ok := Acquire("203.0.113.2"); !ok {
		t.Fatal("a different client must have its own budget")
	}

	// Releasing frees the slot again.
	r1()
	if _, ok := Acquire("203.0.113.1"); !ok {
		t.Fatal("a released slot must be reusable")
	}
	r2()
}

// TestAcquire_EnforcesTheGlobalCeiling pins that a distributed flood
// cannot exceed the machine's capacity even when no single address
// stands out.
func TestAcquire_EnforcesTheGlobalCeiling(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxInFlightPerClient: 10, MaxInFlightTotal: 2})

	if _, ok := Acquire("198.51.100.1"); !ok {
		t.Fatal("the first slot must be granted")
	}
	if _, ok := Acquire("198.51.100.2"); !ok {
		t.Fatal("the second slot must be granted")
	}
	if _, ok := Acquire("198.51.100.3"); ok {
		t.Fatal("the global ceiling must refuse a third concurrent request")
	}
}

// TestAcquire_ReleaseIsIdempotent pins that a double release cannot
// corrupt the counters (a `defer` plus an explicit release is an easy
// way to produce one).
func TestAcquire_ReleaseIsIdempotent(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxInFlightPerClient: 1, MaxInFlightTotal: 1})

	release, ok := Acquire("203.0.113.9")
	if !ok {
		t.Fatal("the slot must be granted")
	}
	release()
	release()

	if total, _ := Stats(); total != 0 {
		t.Fatalf("a double release must not drive the counter negative; got %d", total)
	}
}

// TestAcquire_ThePerClientMapDoesNotGrow pins that the per-address map
// is bounded by the number of addresses HOLDING a slot, not by the
// number ever seen — otherwise an attacker cycling addresses grows it
// without limit.
func TestAcquire_ThePerClientMapDoesNotGrow(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxInFlightPerClient: 4, MaxInFlightTotal: 1000})

	for i := range 500 {
		release, ok := Acquire(itoa(int64(i)))
		if !ok {
			t.Fatalf("slot %d must be granted", i)
		}
		release()
	}

	if _, clients := Stats(); clients != 0 {
		t.Fatalf("a released address must be removed from the map; got %d entries", clients)
	}
}

// TestGate_RefusesADeclaredOversizeBody pins the cheapest refusal path
// end to end, and that it is recorded in the ledger.
func TestGate_RefusesADeclaredOversizeBody(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxBodyBytes: 1024, MaxBodyBytesUpload: 4096})

	d := Gate("203.0.113.5:1234", http.Header{}, "/api/memos", 1<<30)
	defer d.Release()

	if d.Allowed {
		t.Fatal("a declared oversize body must be refused")
	}
	if d.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("the refusal must be a 413; got %d", d.Status)
	}
	if s := Take(0); s.Refusals == 0 {
		t.Fatal("a refusal must be recorded in the ledger")
	}
}

// TestGate_UsesTheUploadCeilingForAnUploadPath pins that the two
// ceilings are applied to the right paths: an upload route gets the
// larger one, everything else the JSON one.
func TestGate_UsesTheUploadCeilingForAnUploadPath(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxBodyBytes: 1024, MaxBodyBytesUpload: 1 << 20})

	if got := BodyLimitFor("/file/attachments/abc"); got != 1<<20 {
		t.Fatalf("an upload path must get the upload ceiling; got %d", got)
	}
	if got := BodyLimitFor("/api/memos"); got != 1024 {
		t.Fatalf("a JSON path must get the JSON ceiling; got %d", got)
	}
}

// TestGate_RefusesWhenTheConcurrencyCeilingIsReached pins the refusal
// path and its status.
func TestGate_RefusesWhenTheConcurrencyCeilingIsReached(t *testing.T) {
	reset(t)
	Configure(Bounds{MaxInFlightPerClient: 1, MaxInFlightTotal: 10})

	first := Gate("203.0.113.7:1", http.Header{}, "/api/memos", 0)
	defer first.Release()
	if !first.Allowed {
		t.Fatal("the first request must be allowed")
	}

	second := Gate("203.0.113.7:2", http.Header{}, "/api/memos", 0)
	defer second.Release()
	if second.Allowed {
		t.Fatal("the second concurrent request from one client must be refused")
	}
	if second.Status != http.StatusTooManyRequests {
		t.Fatalf("the refusal must be a 429; got %d", second.Status)
	}
}

// TestClientOf_IgnoresAForwardingHeaderFromAnUntrustedPeer is the
// security property: a client must never be able to choose its own
// bucket by sending a header.
func TestClientOf_IgnoresAForwardingHeaderFromAnUntrustedPeer(t *testing.T) {
	reset(t)
	SetTrustedProxies([]string{"none"})

	header := http.Header{}
	header.Set("X-Forwarded-For", "1.2.3.4")

	got := ClientOf("203.0.113.10:5555", header)
	if got != "203.0.113.10" {
		t.Fatalf("an untrusted peer's header must be ignored; got %q", got)
	}
}

// TestClientOf_TrustsAForwardingHeaderFromATrustedProxy pins the other
// half: behind a real proxy the client address is the forwarded one.
func TestClientOf_TrustsAForwardingHeaderFromATrustedProxy(t *testing.T) {
	reset(t)
	SetTrustedProxies([]string{"private"})

	header := http.Header{}
	header.Set("X-Forwarded-For", "203.0.113.99")

	got := ClientOf("127.0.0.1:5555", header)
	if got != "203.0.113.99" {
		t.Fatalf("a trusted proxy's forwarded address must be used; got %q", got)
	}
}

// TestClientOf_WalksTheChainFromTheRight pins that a client cannot
// prepend a fake entry to the chain and have it believed.
func TestClientOf_WalksTheChainFromTheRight(t *testing.T) {
	reset(t)
	SetTrustedProxies([]string{"private"})

	header := http.Header{}
	// The client sent "9.9.9.9"; the proxy appended the real client.
	header.Set("X-Forwarded-For", "9.9.9.9, 203.0.113.50")

	got := ClientOf("127.0.0.1:5555", header)
	if got != "203.0.113.50" {
		t.Fatalf("the chain must be walked from the right; got %q", got)
	}
}

// TestPathOf_DropsTheQueryString pins that a credential in a query
// string never reaches the log.
func TestPathOf_DropsTheQueryString(t *testing.T) {
	got := PathOf("/api/files?access_token=SECRET&share_token=ALSO_SECRET")
	if strings.Contains(got, "SECRET") {
		t.Fatalf("the query string must never be logged; got %q", got)
	}
	if got != "/api/files" {
		t.Fatalf("the path must survive intact; got %q", got)
	}
}

// TestPathOf_CapsTheLength pins that an attacker cannot write an
// arbitrarily long line into the log stream.
func TestPathOf_CapsTheLength(t *testing.T) {
	got := PathOf("/" + strings.Repeat("a", 5000))
	if len([]rune(got)) > 300 {
		t.Fatalf("a logged path must be capped; got %d runes", len([]rune(got)))
	}
}

// TestTake_OrdersTheHeaviestOffenderFirst pins that the ledger answers
// "who did this" with the right address at the top.
func TestTake_OrdersTheHeaviestOffenderFirst(t *testing.T) {
	reset(t)

	RecordRequest("198.51.100.1", "/a", 10)
	RecordRefusal("198.51.100.2", "/b", "body_too_large", "x")
	RecordRefusal("198.51.100.2", "/b", "body_too_large", "x")
	RecordRefusal("198.51.100.2", "/b", "body_too_large", "x")

	s := Take(10)
	if len(s.Top) == 0 {
		t.Fatal("the ledger must hold entries")
	}
	if s.Top[0].Address != "198.51.100.2" {
		t.Fatalf("the heaviest offender must be first; got %q", s.Top[0].Address)
	}
	if s.Top[0].Refusals != 3 {
		t.Fatalf("the refusal count must be exact; got %d", s.Top[0].Refusals)
	}
	if s.Top[0].TopPath != "/b" {
		t.Fatalf("the top path must be tracked; got %q", s.Top[0].TopPath)
	}
}

// TestTheLedgerIsBounded pins that the forensics tool cannot itself be
// exhausted: an attacker cycling addresses evicts their own old entries
// rather than growing the map.
func TestTheLedgerIsBounded(t *testing.T) {
	reset(t)

	for i := range ledgerCapacity * 3 {
		RecordRequest("10.0.0."+itoa(int64(i%256))+":"+itoa(int64(i)), "/x", 1)
	}

	s := Take(0)
	if len(s.Top) > ledgerCapacity {
		t.Fatalf("the ledger must stay bounded; got %d entries", len(s.Top))
	}
}

// TestSingleFlight_CollapsesConcurrentCalls pins that a stampede for
// one key costs ONE unit of work, which is what makes a thumbnail decode
// safe under concurrency.
func TestSingleFlight_CollapsesConcurrentCalls(t *testing.T) {
	flight := NewSingleFlight()

	var calls int
	var mu sync.Mutex
	start := make(chan struct{})
	done := make(chan struct{})

	fn := func() ([]byte, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-start
		return []byte("payload"), nil
	}

	for range 8 {
		go func() {
			_, _ = flight.Do("same-key", fn)
			done <- struct{}{}
		}()
	}

	// Let every goroutine reach the flight, then release the one call.
	time.Sleep(20 * time.Millisecond)
	close(start)
	for range 8 {
		<-done
	}

	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 1 {
		t.Fatalf("concurrent calls for one key must collapse into one; got %d", got)
	}
}

// TestSingleFlight_DifferentKeysDoNotBlock pins that the flight is per
// key, so an unrelated request is not held behind a slow one.
func TestSingleFlight_DifferentKeysDoNotBlock(t *testing.T) {
	flight := NewSingleFlight()

	release := make(chan struct{})
	go func() { _, _ = flight.Do("slow", func() ([]byte, error) { <-release; return nil, nil }) }()

	time.Sleep(10 * time.Millisecond)
	if _, err := flight.Do("fast", func() ([]byte, error) { return []byte("ok"), nil }); err != nil {
		t.Fatalf("a different key must not be blocked; got %v", err)
	}
	close(release)
}

// TestConfigure_FillsZeroValuesWithTheDefaults pins that a partial
// override cannot silently disable a bound — which is what reading a
// zero as "unlimited" would do.
func TestConfigure_FillsZeroValuesWithTheDefaults(t *testing.T) {
	reset(t)

	got := Configure(Bounds{MaxBodyBytes: 512})
	if got.MaxBodyBytes != 512 {
		t.Fatalf("an explicit value must be kept; got %d", got.MaxBodyBytes)
	}
	if got.MaxInFlightTotal != Defaults().MaxInFlightTotal {
		t.Fatalf("a zero must fall back to the default, not to unlimited; got %d", got.MaxInFlightTotal)
	}
	if got.MaxBodyBytesUpload != Defaults().MaxBodyBytesUpload {
		t.Fatalf("a zero must fall back to the default; got %d", got.MaxBodyBytesUpload)
	}
}

// TestFromEnv_IgnoresAnInvalidBound pins that a typo in a hardening knob
// keeps the default rather than disabling the bound.
func TestFromEnv_IgnoresAnInvalidBound(t *testing.T) {
	t.Setenv("RIFF_GUARD_MAX_BODY_BYTES", "not-a-number")
	if got := FromEnv().MaxBodyBytes; got != Defaults().MaxBodyBytes {
		t.Fatalf("an invalid bound must keep the default; got %d", got)
	}

	t.Setenv("RIFF_GUARD_MAX_BODY_BYTES", "0")
	if got := FromEnv().MaxBodyBytes; got != Defaults().MaxBodyBytes {
		t.Fatalf("a zero bound must keep the default, not mean unlimited; got %d", got)
	}
}

// TestFromEnv_HonoursAValidOverride pins that an operator can raise a
// ceiling.
func TestFromEnv_HonoursAValidOverride(t *testing.T) {
	t.Setenv("RIFF_GUARD_MAX_BODY_BYTES", "2048")
	if got := FromEnv().MaxBodyBytes; got != 2048 {
		t.Fatalf("a valid override must be honoured; got %d", got)
	}
}

// TestTheIdleTimeoutDefaultIsFinite pins the slowloris-adjacent fix at
// the level this package owns: the DEFAULT must be finite, because
// PocketBase leaves `http.Server.IdleTimeout` at zero and zero means a
// keep-alive connection may sit idle forever, holding a goroutine and
// its read buffers. main.go assigns this value on OnServe.
func TestTheIdleTimeoutDefaultIsFinite(t *testing.T) {
	if Defaults().IdleTimeout <= 0 {
		t.Fatal("the default idle timeout must be finite; PocketBase leaves it zero (unlimited)")
	}
	if Defaults().ReadHeaderTimeout <= 0 {
		t.Fatal("the default read-header timeout must be finite")
	}
}

// TestIsBodyTooLarge_DistinguishesTheSentinel pins that a caller can
// tell a size refusal from a network failure.
func TestIsBodyTooLarge_DistinguishesTheSentinel(t *testing.T) {
	if !IsBodyTooLarge(ErrBodyTooLarge) {
		t.Fatal("the sentinel must be recognised")
	}
	if IsBodyTooLarge(errors.New("connection reset")) {
		t.Fatal("an unrelated error must not be read as a size refusal")
	}
}

// readerFunc adapts a function to io.Reader.
type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
