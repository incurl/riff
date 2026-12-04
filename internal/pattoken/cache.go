package pattoken

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

// # WHY THIS FILE EXISTS
//
// `Verify` authenticates a personal access token by scanning the WHOLE
// `personal_access_tokens` table and running a bcrypt comparison per
// row — a bcrypt compare at the default cost is roughly 50-100 ms, and
// it cannot be indexed because the stored value is a digest.
//
// That is fine for one request. It is a denial-of-service for a public
// instance with one shared CPU: every request that carries a PAT (or,
// worse, a WRONG token that happens to start with `memos_pat_` — the
// prefix check is the only gate before the scan) costs N bcrypt
// operations, and the machine has no spare CPU to absorb a handful of
// them. A single client sending a few requests per second pins the
// instance's only CPU and everything else — the SPA, the forum, the
// health check Fly uses to decide whether the machine is alive —
// queues behind it. That presents as "the machine became unusable"
// with no error anywhere, because nothing failed: the requests are
// simply all slow.
//
// This cache turns the repeated cost into a constant one:
//
//   - A VERIFIED token is remembered for a short TTL, so a client
//     making a normal series of requests pays the bcrypt cost once
//     instead of once per request.
//   - A REJECTED token is remembered too, and this is the more
//     important half: a flood of bogus `memos_pat_*` values is the
//     cheapest possible way to make the scan run, and remembering the
//     rejection means the second request for the same value costs a map
//     lookup. The scan still runs once per distinct bogus value.
//
// # WHAT IS NOT CACHED, AND WHY
//
// The cache holds a token's IDENTITY, never the token. The key is a
// SHA-256 of the raw token, so the plaintext is not in memory beyond
// the request that presented it, and the cache is in-process and
// disappears with the process.
//
// # INVALIDATION
//
// A PAT is revocable, and revocation has to take effect promptly —
// that is the whole reason a PAT exists rather than a stateless JWT.
// The cache therefore bounds its own staleness with a SHORT positive
// TTL (a minute), so a deleted token stops working within that window
// rather than at the end of a long-lived entry. The negative TTL is
// shorter still, because a negative entry that outlives a
// just-created token would refuse a legitimate client.
//
// The cache is deliberately NOT invalidated by a delete hook: a hook
// would have to reach into this package's state from another one, and
// a short TTL gives the same guarantee without the coupling.

const (
	// positiveTTL is how long a verified token's identity is reused.
	// It is short because a PAT is revocable and revocation must be
	// felt promptly; a minute is long enough that a normal burst of
	// requests pays one bcrypt scan, and short enough that a revoked
	// token is refused quickly.
	positiveTTL = 60 * time.Second

	// negativeTTL is how long a rejection is remembered. It is shorter
	// than positiveTTL so a token created after a failed attempt is not
	// refused by a stale negative entry.
	negativeTTL = 30 * time.Second

	// maxEntries bounds the cache so it cannot itself be exhausted by an
	// attacker who sends a million DISTINCT bogus tokens — each of which
	// would otherwise cost a full table scan AND a cache entry. When the
	// cache is full, entries are evicted rather than the cache growing.
	maxEntries = 4096
)

type cacheEntry struct {
	// userID is the verified owner's id; empty for a negative entry.
	userID string
	// expiresAt is when the entry stops being trusted.
	expiresAt time.Time
	// negative marks a rejection.
	negative bool
}

type verifyCache struct {
	mu      sync.RWMutex
	entries map[string]cacheEntry
}

var cache = &verifyCache{entries: map[string]cacheEntry{}}

// cacheKey derives the cache key for a raw token.
//
// A salted or keyed hash is unnecessary here and would cost a key
// management story for no benefit: the input is a high-entropy random
// token that is never stored, and the digest is only ever compared
// against digests of tokens the same process was handed. SHA-256 is
// used rather than the raw value so the cache never holds the token.
func cacheKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// lookup returns a cached verdict for raw, if one is still valid.
//
// The returned userID is empty for a negative entry; ok reports whether
// the cache had an answer at all.
func (c *verifyCache) lookup(raw string) (userID string, negative, ok bool) {
	key := cacheKey(raw)

	c.mu.RLock()
	entry, found := c.entries[key]
	c.mu.RUnlock()

	if !found || time.Now().After(entry.expiresAt) {
		return "", false, false
	}
	return entry.userID, entry.negative, true
}

// store records a verdict for raw.
func (c *verifyCache) store(raw, userID string, negative bool) {
	key := cacheKey(raw)
	ttl := positiveTTL
	if negative {
		ttl = negativeTTL
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	if len(c.entries) >= maxEntries {
		c.evictLocked()
	}
	c.entries[key] = cacheEntry{
		userID:    userID,
		expiresAt: time.Now().Add(ttl),
		negative:  negative,
	}
}

// evictLocked makes room in a full cache.
//
// It first drops expired entries, which is the common case: a cache
// that has been full for a while is mostly stale. If that freed
// nothing, it clears the map outright — a bounded cache that loses its
// contents degrades to the previous behaviour (a scan per request),
// which is correct, whereas an unbounded one is a memory leak an
// attacker can drive.
func (c *verifyCache) evictLocked() {
	now := time.Now()
	for key, entry := range c.entries {
		if now.After(entry.expiresAt) {
			delete(c.entries, key)
		}
	}
	if len(c.entries) < maxEntries {
		return
	}
	// Nothing expired: start over. Correctness is unaffected because
	// every entry is only a cache of a verdict `Verify` can recompute.
	c.entries = map[string]cacheEntry{}
}

// ResetCache clears every cached verdict. It is exported for tests and
// for an operator action that must not serve a stale identity.
func ResetCache() {
	cache.mu.Lock()
	cache.entries = map[string]cacheEntry{}
	cache.mu.Unlock()
}

// cacheSize reports how many entries the cache holds, for a test that
// pins the bound.
func cacheSize() int {
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	return len(cache.entries)
}

// cachedVerify is the cached front door to the bcrypt scan.
//
// It answers from the cache when it can, and otherwise runs the scan and
// records the verdict. `scan` is the real work and `resolve` re-reads a
// cached identity; both are injected so the cache's behaviour is
// testable without a database, and so the resolver is the CALLER'S app
// rather than a package-level one — a test binary runs several apps at
// once, and a package-level resolver would answer for the wrong one.
func cachedVerify(raw string, scan func() (*core.Record, error), resolve func(string) (*core.Record, error)) (*core.Record, error) {
	if raw == "" {
		return nil, nil
	}

	if userID, negative, ok := cache.lookup(raw); ok {
		if negative {
			// A remembered rejection: no scan, no bcrypt, no DB write.
			// This is the half that matters most, because a flood of
			// bogus `memos_pat_*` values is the cheapest way to make
			// the scan run.
			return nil, nil
		}
		// The identity is cached but the RECORD is not: a cached user id
		// is re-resolved so a deleted account is not served from the
		// cache. That is a single indexed read, which is the whole
		// point — the expensive part was the bcrypt scan.
		//
		// An EMPTY cached id is not a verdict, it is a cache that was
		// populated with a record carrying no id; falling through to the
		// scan is the only correct answer, because returning
		// (nil, nil) here would refuse a token the scan would accept.
		if userID != "" {
			if rec, err := resolve(userID); err == nil && rec != nil {
				return rec, nil
			}
		}
		// The account is gone (or the app was torn down): fall through
		// to the scan, which produces the authoritative answer.
	}

	rec, err := scan()
	switch {
	case err != nil:
		// An error is not a verdict about the token, so it is NOT
		// cached: a transient failure must not make a valid token look
		// rejected for the next half minute.
		return nil, err
	case rec == nil:
		cache.store(raw, "", true)
		return nil, nil
	default:
		// Only a record with a real id is cacheable: caching an empty
		// id would make the next call fall through again, which is
		// correct but pointless, and worse, it would look like a hit.
		if rec.Id != "" {
			cache.store(raw, rec.Id, false)
		}
		return rec, nil
	}
}
