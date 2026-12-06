package pipeline

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPool_BoundsTheConcurrency is the whole point of the pool: on a 256 MB
// machine, one goroutine per sub-task is how the process runs out of memory instead
// of merely running slowly.
func TestPool_BoundsTheConcurrency(t *testing.T) {
	const (
		tasks    = 12
		poolSize = 3
		holdFor  = 20 * time.Millisecond
	)

	pool := NewPool(poolSize)
	require.Equal(t, poolSize, pool.Size())

	var inFlight atomic.Int32
	var peak atomic.Int32

	batch := make([]Task, 0, tasks)
	for index := 0; index < tasks; index++ {
		batch = append(batch, func(context.Context) error {
			current := inFlight.Add(1)
			for {
				observed := peak.Load()
				if current <= observed || peak.CompareAndSwap(observed, current) {
					break
				}
			}

			time.Sleep(holdFor)
			inFlight.Add(-1)

			return nil
		})
	}

	started := time.Now()
	errs := pool.Run(context.Background(), batch)
	elapsed := time.Since(started)

	require.Len(t, errs, tasks)
	assert.NoError(t, FirstError(errs))

	assert.LessOrEqual(t, peak.Load(), int32(poolSize),
		"the pool must never exceed its size; peaked at %d", peak.Load())
	assert.Greater(t, peak.Load(), int32(1), "the pool must actually run tasks concurrently")

	// 12 tasks in waves of 3 is 4 waves; a serial run would be 12.
	assert.Less(t, elapsed, tasks*holdFor, "the batch must not have run serially")
}

// TestPool_ReportsEveryError pins that a batch of independent checks reports them
// all: stopping at the first failure tells an author about one problem and hides the
// rest.
func TestPool_ReportsEveryError(t *testing.T) {
	pool := NewPool(2)

	first := errors.New("first")
	third := errors.New("third")

	errs := pool.Run(context.Background(), []Task{
		func(context.Context) error { return first },
		func(context.Context) error { return nil },
		func(context.Context) error { return third },
	})

	require.Len(t, errs, 3)
	assert.ErrorIs(t, errs[0], first)
	assert.NoError(t, errs[1])
	assert.ErrorIs(t, errs[2], third)
	assert.ErrorIs(t, FirstError(errs), first)
}

// TestPool_AZeroSizeRunsOneAtATime pins the floor: a pool that can run nothing
// would deadlock, so a size below one is one.
func TestPool_AZeroSizeRunsOneAtATime(t *testing.T) {
	assert.Equal(t, 1, NewPool(0).Size())
	assert.Equal(t, 1, NewPool(-5).Size())
}

// TestPool_ACancelledBatchReportsTheUnrunTasks pins that a cancellation is visible
// per task: reading nil for a task that never ran would look like success.
func TestPool_ACancelledBatchReportsTheUnrunTasks(t *testing.T) {
	pool := NewPool(1)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var ran sync.Mutex
	var ranCount int

	errs := pool.Run(ctx, []Task{
		func(context.Context) error {
			ran.Lock()
			ranCount++
			ran.Unlock()
			return nil
		},
		func(context.Context) error { return nil },
	})

	require.Len(t, errs, 2)
	for index, err := range errs {
		assert.ErrorIs(t, err, context.Canceled, "task %d must report the cancellation", index)
	}

	ran.Lock()
	defer ran.Unlock()
	assert.Equal(t, 0, ranCount, "no task may run under a cancelled context")
}
