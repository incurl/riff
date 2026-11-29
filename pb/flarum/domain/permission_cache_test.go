package domain

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingStore counts the reads and can be told to fail.
type countingStore struct {
	mu    sync.Mutex
	reads int
	err   error
	rows  []PermissionRow
}

func (s *countingStore) PermissionRowsFor(_ []string, _ string) ([]PermissionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	return s.rows, nil
}

func (s *countingStore) Reads() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.reads
}

// TestPermissionCache_TheSameQuestionIsReadOnce pins the cache.
//
// The answer depends only on the caller's GROUPS and the ACTION, so a page
// that asks the same question for every post must read the rows ONCE.
func TestPermissionCache_TheSameQuestionIsReadOnce(t *testing.T) {
	store := &countingStore{rows: []PermissionRow{{Group: "g1", Permission: "reply", Allowed: true}}}
	cache := NewPermissionCache()

	for i := 0; i < 20; i++ {
		rows, err := cache.Load(store, []string{"g1"}, "reply")
		require.NoError(t, err)
		require.Len(t, rows, 1)
	}

	assert.Equal(t, 1, store.Reads(), "twenty identical questions must cost ONE read")
}

// TestPermissionCache_TheGroupOrderIsNotPartOfTheQuestion pins the key.
//
// The same set of groups reaches the service in a different order depending
// on where it came from (the actor's own list, the guest fallback, the group
// store's order), and the order is not part of the question. A key that
// included it would miss the cache on half the calls and quietly halve the
// benefit.
func TestPermissionCache_TheGroupOrderIsNotPartOfTheQuestion(t *testing.T) {
	store := &countingStore{rows: []PermissionRow{{Group: "g1", Permission: "reply", Allowed: true}}}
	cache := NewPermissionCache()

	_, err := cache.Load(store, []string{"g1", "g2", "g3"}, "reply")
	require.NoError(t, err)
	_, err = cache.Load(store, []string{"g3", "g1", "g2"}, "reply")
	require.NoError(t, err)

	assert.Equal(t, 1, store.Reads(), "the group order must not change the key")
}

// TestPermissionCache_AFailureIsCached pins that a failed read is not
// retried per row.
//
// A listing that asks twenty questions and fails on all of them would
// otherwise hit the database twenty times — and the failure is the same
// failure every time.
func TestPermissionCache_AFailureIsCached(t *testing.T) {
	store := &countingStore{err: errors.New("the table is gone")}
	cache := NewPermissionCache()

	for i := 0; i < 5; i++ {
		_, err := cache.Load(store, []string{"g1"}, "reply")
		require.Error(t, err)
	}

	assert.Equal(t, 1, store.Reads(), "a failed read must not be repeated per row")
}

// TestPermissionCache_TheCacheIsSafeForConcurrentUse pins the concurrency.
//
// A forum request fans out over several goroutines, and two of them can ask
// the same question at once. Without the mutex the map would race, and the
// race detector would report it.
func TestPermissionCache_TheCacheIsSafeForConcurrentUse(t *testing.T) {
	store := &countingStore{rows: []PermissionRow{{Group: "g1", Permission: "reply", Allowed: true}}}
	cache := NewPermissionCache()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			_, err := cache.Load(store, []string{"g1"}, "reply")
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	// The reads may be more than one (a race between the check and the
	// fill is allowed — it is a CACHE, not a lock), but never one per
	// goroutine.
	assert.LessOrEqual(t, store.Reads(), 4, "concurrent identical questions must not each read the table")
}

// TestPermissionCache_TheContextCarriesTheCache pins the request scope.
//
// The cache is installed in the request context, so it is per request by
// construction and cannot leak between callers.
func TestPermissionCache_TheContextCarriesTheCache(t *testing.T) {
	ctx := WithPermissionCache(context.Background())

	cache := PermissionCacheFrom(ctx)
	require.NotNil(t, cache, "the context must carry the cache")

	// A context without one is valid: the service then reads the store
	// directly.
	assert.Nil(t, PermissionCacheFrom(context.Background()))

	// And the cache is per context, not shared.
	other := PermissionCacheFrom(WithPermissionCache(context.Background()))
	assert.NotSame(t, cache, other, "each request must get its own cache")
}

// TestPermissionCache_TheServiceUsesTheCache pins the wiring: the permission
// service reads the rows THROUGH the cache when the context carries one, and
// straight from the store when it does not.
func TestPermissionCache_TheServiceUsesTheCache(t *testing.T) {
	store := &countingStore{rows: []PermissionRow{{Group: "g1", Permission: "reply", Allowed: true}}}
	service := NewPermissionService(store, nil)

	actor := ActorFor("u1", false, []string{"g1"})

	// Without a cache: every check reads the store.
	for i := 0; i < 5; i++ {
		allowed, err := service.Can(context.Background(), actor, "reply", "discussion", "d1")
		require.NoError(t, err)
		assert.True(t, allowed)
	}
	assert.Equal(t, 5, store.Reads(), "without a cache the store is read every time")

	// With a cache: one read.
	store.mu.Lock()
	store.reads = 0
	store.mu.Unlock()

	ctx := WithPermissionCache(context.Background())
	for i := 0; i < 5; i++ {
		allowed, err := service.Can(ctx, actor, "reply", "discussion", "d1")
		require.NoError(t, err)
		assert.True(t, allowed)
	}
	assert.Equal(t, 1, store.Reads(), "with a cache the store is read once")
}
