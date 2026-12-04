package pattoken

import (
	"errors"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

// # WHY THESE TESTS EXIST
//
// The cache in front of the bcrypt scan is a security control, not a
// performance nicety: it is what stops a handful of requests per second
// from pinning a single shared CPU. A cache that is wrong in the
// permissive direction would be worse than no cache — it would serve an
// identity for a token that was revoked. So the tests pin both halves:
// that a repeat costs no scan, and that a revocation is still felt.

// TestCachedVerify_ASecondCallForTheSameTokenDoesNotScan is the whole
// point of the cache.
func TestCachedVerify_ASecondCallForTheSameTokenDoesNotScan(t *testing.T) {
	ResetCache()
	user := seedUser(t, newTestApp(t), "cache-hit")

	scans := 0
	scan := func() (*core.Record, error) {
		scans++
		return user, nil
	}
	resolve := func(string) (*core.Record, error) { return user, nil }

	// The first call scans and caches.
	if _, err := cachedVerify("memos_pat_abc", scan, resolve); err != nil {
		t.Fatalf("the first verify must succeed; got %v", err)
	}
	if scans != 1 {
		t.Fatalf("the first call must scan once; got %d", scans)
	}

	// The second must not.
	if _, err := cachedVerify("memos_pat_abc", scan, resolve); err != nil {
		t.Fatalf("the second verify must succeed; got %v", err)
	}
	if scans != 1 {
		t.Fatalf("a cached token must not scan again; got %d scans", scans)
	}
}

// TestCachedVerify_ARejectionIsRemembered is the half that matters most
// for a flood: a bogus `memos_pat_*` value is the cheapest possible way
// to make the full table scan run, and the second request for the same
// value must cost a map lookup.
func TestCachedVerify_ARejectionIsRemembered(t *testing.T) {
	ResetCache()

	scans := 0
	scan := func() (*core.Record, error) {
		scans++
		return nil, nil // no such token
	}
	resolve := func(string) (*core.Record, error) { return nil, errors.New("no") }

	for range 5 {
		if rec, err := cachedVerify("memos_pat_bogus", scan, resolve); rec != nil || err != nil {
			t.Fatalf("a bogus token must stay unauthenticated; got rec=%v err=%v", rec, err)
		}
	}
	if scans != 1 {
		t.Fatalf("a repeated bogus token must scan once, not five times; got %d", scans)
	}
}

// TestCachedVerify_AnErrorIsNotCached pins that a transient failure
// does not make a valid token look rejected for the next half minute.
func TestCachedVerify_AnErrorIsNotCached(t *testing.T) {
	ResetCache()

	scans := 0
	scan := func() (*core.Record, error) {
		scans++
		return nil, errors.New("database is busy")
	}
	resolve := func(string) (*core.Record, error) { return nil, errors.New("no") }

	if _, err := cachedVerify("memos_pat_x", scan, resolve); err == nil {
		t.Fatal("the error must be returned")
	}
	if _, err := cachedVerify("memos_pat_x", scan, resolve); err == nil {
		t.Fatal("the error must be returned again")
	}
	if scans != 2 {
		t.Fatalf("an error must not be cached as a verdict; got %d scans", scans)
	}
}

// TestCachedVerify_ADeletedAccountFallsThroughToTheScan is the
// correctness half: a cached user id whose record is gone must NOT be
// served from the cache.
func TestCachedVerify_ADeletedAccountFallsThroughToTheScan(t *testing.T) {
	ResetCache()
	user := seedUser(t, newTestApp(t), "cache-stale")

	scans := 0
	scan := func() (*core.Record, error) {
		scans++
		return user, nil
	}
	// The resolver reports the account is gone.
	resolve := func(string) (*core.Record, error) { return nil, errors.New("record not found") }

	if _, err := cachedVerify("memos_pat_y", scan, resolve); err != nil {
		t.Fatalf("the first verify must succeed; got %v", err)
	}
	if scans != 1 {
		t.Fatalf("the first call must scan; got %d", scans)
	}

	// The cached id no longer resolves, so the scan must run again
	// rather than the cache answering.
	if _, err := cachedVerify("memos_pat_y", scan, resolve); err != nil {
		t.Fatalf("the second verify must succeed; got %v", err)
	}
	if scans != 2 {
		t.Fatalf("a stale cached identity must fall through to the scan; got %d scans", scans)
	}
}

// TestCachedVerify_AnEmptyTokenIsNeverCached pins that the empty string
// is not a cacheable key.
func TestCachedVerify_AnEmptyTokenIsNeverCached(t *testing.T) {
	ResetCache()

	scans := 0
	scan := func() (*core.Record, error) { scans++; return nil, nil }
	resolve := func(string) (*core.Record, error) { return nil, errors.New("no") }

	if rec, err := cachedVerify("", scan, resolve); rec != nil || err != nil {
		t.Fatalf("an empty token must be unauthenticated; got rec=%v err=%v", rec, err)
	}
	if scans != 0 {
		t.Fatalf("an empty token must not reach the scan at all; got %d", scans)
	}
}

// TestTheCacheKeyIsNotTheToken pins that the cache never holds a
// plaintext token: the key is a digest.
func TestTheCacheKeyIsNotTheToken(t *testing.T) {
	const raw = "memos_pat_supersecretvalue"
	key := cacheKey(raw)

	if key == raw {
		t.Fatal("the cache key must not be the raw token")
	}
	if len(key) != 64 {
		t.Fatalf("the cache key must be a SHA-256 hex digest; got %d chars", len(key))
	}
	for _, secret := range []string{"supersecret", raw} {
		if contains(key, secret) {
			t.Fatalf("the cache key must not contain any part of the token; key=%q", key)
		}
	}
}

// TestTheCacheIsBounded pins that the cache cannot itself be exhausted
// by an attacker sending many DISTINCT bogus tokens — each of which
// would otherwise cost a full table scan AND a cache entry.
func TestTheCacheIsBounded(t *testing.T) {
	ResetCache()

	for i := range maxEntries * 3 {
		cache.store("memos_pat_"+itoa(i), "user"+itoa(i), false)
	}

	if got := cacheSize(); got > maxEntries {
		t.Fatalf("the cache must stay bounded at %d; got %d", maxEntries, got)
	}
}

// TestAnExpiredEntryIsNotServed pins the revocation window: an entry
// past its TTL must not be trusted.
func TestAnExpiredEntryIsNotServed(t *testing.T) {
	ResetCache()

	cache.store("memos_pat_ttl", "user1", false)

	// Force the entry to be expired.
	cache.mu.Lock()
	key := cacheKey("memos_pat_ttl")
	entry := cache.entries[key]
	entry.expiresAt = time.Now().Add(-time.Second)
	cache.entries[key] = entry
	cache.mu.Unlock()

	if _, _, ok := cache.lookup("memos_pat_ttl"); ok {
		t.Fatal("an expired entry must not be served")
	}
}

// TestANegativeEntryExpiresSoonerThanAPositiveOne pins the asymmetry:
// a negative entry that outlived a just-created token would refuse a
// legitimate client, so its TTL is shorter.
func TestANegativeEntryExpiresSoonerThanAPositiveOne(t *testing.T) {
	if negativeTTL >= positiveTTL {
		t.Fatalf("the negative TTL (%v) must be shorter than the positive one (%v)",
			negativeTTL, positiveTTL)
	}
}

// TestTheTTLsAreShortEnoughForRevocation pins that a revoked PAT is
// felt promptly — the whole reason a PAT exists over a stateless JWT.
func TestTheTTLsAreShortEnoughForRevocation(t *testing.T) {
	if positiveTTL > 5*time.Minute {
		t.Fatalf("a revoked token must stop working within minutes; positive TTL is %v", positiveTTL)
	}
	if negativeTTL > time.Minute {
		t.Fatalf("a negative entry must not outlive a newly created token; TTL is %v", negativeTTL)
	}
}

// TestShouldStamp_ThrottlesTheAuditWrite pins that last_used_at is not
// written on every request: it is a DB write contending for SQLite's
// single writer, and a valid-token flood would otherwise spend the
// instance's write capacity on a timestamp.
func TestShouldStamp_ThrottlesTheAuditWrite(t *testing.T) {
	app := newTestApp(t)
	now := time.Now().UTC()

	// A token row with the column the throttle reads.
	collection, err := app.FindCollectionByNameOrId(Collection)
	if err != nil {
		t.Fatalf("the token collection must exist: %v", err)
	}
	row := core.NewRecord(collection)
	row.Set("user", seedUser(t, app, "stamp").Id)
	row.Set("token_hash", "x")
	row.Set("last_used_at", now.Add(-time.Second))
	if err := app.Save(row); err != nil {
		t.Fatalf("seed a token row: %v", err)
	}

	if shouldStamp(row, now) {
		t.Fatal("a just-stamped token must not be written again")
	}

	stale := core.NewRecord(collection)
	stale.Set("user", row.GetString("user"))
	stale.Set("token_hash", "y")
	stale.Set("last_used_at", now.Add(-2*lastUsedStampInterval))
	if err := app.Save(stale); err != nil {
		t.Fatalf("seed a stale token row: %v", err)
	}
	if !shouldStamp(stale, now) {
		t.Fatal("a stale stamp must be refreshed")
	}

	// An unstamped row is always worth a write.
	blank := core.NewRecord(collection)
	blank.Set("user", row.GetString("user"))
	blank.Set("token_hash", "z")
	if err := app.Save(blank); err != nil {
		t.Fatalf("seed an unstamped token row: %v", err)
	}
	if !shouldStamp(blank, now) {
		t.Fatal("an unstamped row must be stamped")
	}
}

// contains reports whether haystack contains needle.
func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// itoa renders an int for a cache key.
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
