package domain

import (
	"context"
	"slices"
	"strings"
	"sync"
)

// The permission read cache.
//
// # The problem
//
// Every permission check reads the permission table. A post listing asks
// several questions PER POST (`canEdit`, `canDelete`, `canReply`, the
// moderator grant, the scoped tag grant), and every one of them read the same
// rows again — the answer depends only on the caller's GROUPS and the ACTION,
// not on the post.
//
// So a page of twenty posts cost twenty reads of the same handful of rows.
//
// # The fix
//
// The rows are cached for the DURATION OF THE REQUEST.
//
// Request-scoped, deliberately, and not app-scoped with invalidation:
//
//   - The permission table changes only when an administrator saves it, which
//     happens on the admin surface — a request of its own. A cache that
//     outlives a request would keep serving the OLD answer to the very next
//     request, and an administrator who revokes a permission would watch it
//     still work. Invalidating correctly therefore means hooking every write
//     path, and a missed hook is a permission that outlives its revocation.
//
//   - The rows are tiny (a forum has a handful of groups and a few dozen
//     permissions) and the number of DISTINCT (groups, action) pairs per
//     request is small — a handful. A request-scoped cache turns twenty reads
//     into two.
//
//   - The cache lives in the CONTEXT, so it is per request by construction
//     and cannot leak between callers the way a package-level cache would.
//
// The cache is SAFE FOR CONCURRENT USE: a forum request fans out over several
// goroutines, and two of them can ask the same question at once.

// permissionCacheKey identifies a cached read.
//
// The group ids are SORTED and joined, because the same set of groups
// reaches the cache in a different order depending on where it came from (the
// actor's own list, the guest fallback, the group store's order), and the
// order is not part of the question.
type permissionCacheKey struct {
	groups string
	action string
}

// PermissionCache is the request-scoped cache of permission rows.
//
// The zero value is not usable; use [NewPermissionCache].
type PermissionCache struct {
	mu    sync.Mutex
	rows  map[permissionCacheKey][]PermissionRow
	errs  map[permissionCacheKey]error
	reads int
}

// NewPermissionCache returns an empty cache.
func NewPermissionCache() *PermissionCache {
	return &PermissionCache{
		rows: map[permissionCacheKey][]PermissionRow{},
		errs: map[permissionCacheKey]error{},
	}
}

// Load returns the rows for a set of groups and an action, reading them
// through the store on the first ask.
//
// A read failure is cached too: a permission check that failed once for this
// request should fail the same way the second time, rather than hitting the
// database again on every post of the page.
func (c *PermissionCache) Load(store PermissionStore, groupIDs []string, action string) ([]PermissionRow, error) {
	if c == nil || store == nil {
		return store.PermissionRowsFor(groupIDs, action)
	}

	key := permissionCacheKey{groups: permissionGroupKey(groupIDs), action: action}

	c.mu.Lock()
	if rows, ok := c.rows[key]; ok {
		c.reads++
		c.mu.Unlock()
		return rows, nil
	}
	if err, ok := c.errs[key]; ok {
		c.reads++
		c.mu.Unlock()
		return nil, err
	}
	c.mu.Unlock()

	rows, err := store.PermissionRowsFor(groupIDs, action)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.errs[key] = err
		return nil, err
	}
	c.rows[key] = rows
	return rows, nil
}

// Reads returns the number of store reads the cache made.
//
// It is the instrument for the test that pins the cache: a listing that asks
// the same question for every post must make ONE read, not one per post.
func (c *PermissionCache) Reads() int {
	if c == nil {
		return 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.reads
}

// permissionGroupKey renders a group set as a stable key.
func permissionGroupKey(groupIDs []string) string {
	if len(groupIDs) == 0 {
		return ""
	}

	// A copy, because the caller's slice must not be reordered.
	sorted := make([]string, len(groupIDs))
	copy(sorted, groupIDs)
	slices.Sort(sorted)

	return strings.Join(sorted, ",")
}

// permissionCacheContextKey is the context key the cache is stored under.
type permissionCacheContextKey struct{}

// WithPermissionCache returns a context carrying a fresh permission cache.
//
// The permission service reads the cache out of the context on every check, so
// a request that wants the cache installs one here.
func WithPermissionCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, permissionCacheContextKey{}, NewPermissionCache())
}

// PermissionCacheFrom returns the cache the context carries, or nil.
//
// A nil cache is valid: the service then reads the store directly, which is
// what happens on a path that never installed one.
func PermissionCacheFrom(ctx context.Context) *PermissionCache {
	if ctx == nil {
		return nil
	}

	cache, ok := ctx.Value(permissionCacheContextKey{}).(*PermissionCache)
	if !ok {
		return nil
	}
	return cache
}
