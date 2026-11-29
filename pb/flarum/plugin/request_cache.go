package plugin

import (
	"context"
	"sync"
)

// The request-scoped cache.
//
// # The problem
//
// A plugin's attributes are computed for EVERY resource of a type on a page.
// A post carries three vote attributes, and each was computed by its own
// query — so a listing of twenty posts asked the same table sixty times.
//
// The three questions are usually ONE: the tally is the sum of the rows, and
// the reader's own vote is the one row that is theirs.
//
// # The fix
//
// A plugin memoizes the answer in the request context, so the attributes of
// one resource share one read.
//
// The cache lives in the CONTEXT, so it is per request by construction: it
// cannot serve one reader's answer to another, and it cannot outlive the
// request that created it. A plugin that writes in the same request
// therefore does not see its own write \u2014 which is the answer the uncached
// code gave too, because each attribute read the rows as they were when it
// ran.
//
// It is safe for concurrent use: a forum request fans out over several
// goroutines, and two of them can ask about the same resource.

// RequestCache memoizes a computed value per request.
//
// The key is the plugin's own: it decides what "the same question" means.
// The value is computed at most once per request per key.
type RequestCache struct {
	mu     sync.Mutex
	values map[string]any
	errs   map[string]error
}

// NewRequestCache returns an empty cache.
func NewRequestCache() *RequestCache {
	return &RequestCache{
		values: map[string]any{},
		errs:   map[string]error{},
	}
}

// Get returns the memoized value for the key, computing it with the given
// function on the first ask.
//
// A computed error is memoized too: a question that failed once should fail
// the same way the second time, rather than hitting the database again for
// every resource on the page.
func (c *RequestCache) Get(key string, compute func() (any, error)) (any, error) {
	if c == nil {
		return compute()
	}

	c.mu.Lock()
	if value, ok := c.values[key]; ok {
		c.mu.Unlock()
		return value, nil
	}
	if err, ok := c.errs[key]; ok {
		c.mu.Unlock()
		return nil, err
	}
	c.mu.Unlock()

	value, err := compute()
	if err != nil {
		c.mu.Lock()
		c.errs[key] = err
		c.mu.Unlock()
		return nil, err
	}

	c.mu.Lock()
	c.values[key] = value
	c.mu.Unlock()

	return value, nil
}

// requestCacheContextKey is the context key the cache is stored under.
type requestCacheContextKey struct{}

// WithRequestCache returns a context carrying a fresh request cache.
//
// The forum installs one on every request (see the module's `mount`), so a
// plugin's memoized reads are per request without the plugin doing anything.
func WithRequestCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestCacheContextKey{}, NewRequestCache())
}

// RequestCacheFrom returns the cache the context carries, or nil.
//
// A nil cache is valid: the value is then computed per ask, which is what
// happens on a path that never installed one.
func RequestCacheFrom(ctx context.Context) *RequestCache {
	if ctx == nil {
		return nil
	}

	cache, ok := ctx.Value(requestCacheContextKey{}).(*RequestCache)
	if !ok {
		return nil
	}
	return cache
}
