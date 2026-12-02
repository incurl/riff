package plugin

import (
	"context"
	"sync"
)

// The per-request batch of resource ids.
//
// # The problem
//
// A plugin's attributes are computed for EVERY resource of a type on a
// page. The subscription extension draws a badge on every discussion of a
// listing, so it reads the reader's state for every discussion on the
// page.
//
// A per-resource read is one query per row: a page of twenty discussions
// is twenty queries, on top of the listing's own. The measurement that
// catches this is the query counter (see `internal/testutil`), and the
// bound that catches it is on the TABLE, not on the total.
//
// # The fix
//
// The handler that fetched the page already knows the page's ids, and the
// plugin's read is ONE query for all of them.
//
// **THE PLUGIN CANNOT KNOW THE PAGE'S IDS BY ITSELF.** The attribute is
// computed for the FIRST resource before the handler has told anybody
// else what the page holds, so a plugin that batched on its own would
// still read one row at a time.
//
// So the handler HANDS the ids over, and the plugin reads them.
//
// # The contract
//
// The batch is per request by construction: it lives in the CONTEXT, so
// it cannot serve one page's ids to another, and it cannot outlive the
// request that created it.
//
// It is an OPTIMISATION, not a dependency. A path that renders a single
// resource never primes the batch, and the plugin reads that one row
// directly.

// The batch kinds.
//
// A kind names the resource type the ids belong to, so two plugins
// working on different types never read each other's ids.
const (
	// BatchDiscussions holds the ids of the discussions a page holds.
	BatchDiscussions = "discussions"
	// BatchPosts holds the ids of the posts a page holds.
	BatchPosts = "posts"
)

// Batch holds the page's resource ids, keyed by their kind.
type Batch struct {
	mu  sync.Mutex
	ids map[string][]string
}

// NewBatch returns an empty batch.
func NewBatch() *Batch {
	return &Batch{ids: map[string][]string{}}
}

// Set records the ids of a kind.
//
// It REPLACES what was there: the page's ids are the page's ids, and a
// second call with a different set is a different page.
//
// The ids are copied, so the caller's slice cannot be mutated under the
// batch afterwards.
func (b *Batch) Set(kind string, ids []string) {
	if b == nil || kind == "" {
		return
	}

	copied := append([]string(nil), ids...)

	b.mu.Lock()
	defer b.mu.Unlock()
	b.ids[kind] = copied
}

// IDs returns the ids of a kind.
//
// It returns nil when the kind was never primed, which is the single
// resource path.
func (b *Batch) IDs(kind string) []string {
	if b == nil || kind == "" {
		return nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ids[kind]
}

// batchContextKey is the context key the batch is stored under.
type batchContextKey struct{}

// WithBatch returns a context carrying a fresh batch.
//
// The forum installs one on every request (see the API server's route
// middleware), so a plugin's batched reads are per request without the
// plugin doing anything.
func WithBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, batchContextKey{}, NewBatch())
}

// BatchFrom returns the batch the context carries, or nil.
//
// A nil batch is valid: the ids are then absent, which is what a path
// that never primed one gets.
func BatchFrom(ctx context.Context) *Batch {
	if ctx == nil {
		return nil
	}
	batch, ok := ctx.Value(batchContextKey{}).(*Batch)
	if !ok {
		return nil
	}
	return batch
}
