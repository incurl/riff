package pipeline

import (
	"context"
	"sync"
)

// Pool runs sub-tasks with a bounded concurrency.
//
// # Why a pool, and not a goroutine per task
//
// The target deployment is a 256 MB machine. An audit pass over a chapter may fan
// out into several independent checks (continuity, voice, canon), and spawning one
// goroutine per check per chapter — while other books are being written — is how a
// process runs out of memory instead of merely running slowly. A pool QUEUES the
// excess: the work still completes, it just completes in waves.
//
// The pool is deliberately small and boring: a buffered channel as a semaphore, no
// unbounded internal queue, and every wait is cancellable through the context.
type Pool struct {
	permits chan struct{}
}

// NewPool returns a pool that runs at most `size` tasks at once.
//
// A size below one is treated as one: a pool that can run nothing would deadlock
// its first caller, and a caller asking for zero concurrency means "one at a time".
func NewPool(size int) *Pool {
	if size < 1 {
		size = 1
	}

	return &Pool{permits: make(chan struct{}, size)}
}

// Size reports how many tasks may run at once.
func (p *Pool) Size() int { return cap(p.permits) }

// Task is one unit of work.
type Task func(ctx context.Context) error

// Run executes the tasks with the pool's concurrency and returns one error per
// task, in the order the tasks were given.
//
// # It does not stop at the first failure
//
// A batch of audit checks is more useful when all of them report: stopping at the
// first failure tells an author about one problem and hides the rest, and the
// checks are independent by construction. A cancelled context DOES stop the
// remaining tasks, because there is nobody left to read their results.
func (p *Pool) Run(ctx context.Context, tasks []Task) []error {
	errors := make([]error, len(tasks))
	if len(tasks) == 0 {
		return errors
	}

	var group sync.WaitGroup

	for index, task := range tasks {
		if err := ctx.Err(); err != nil {
			// Fill the remainder with the cancellation so the caller can see that the
			// tasks never ran, rather than reading nil as success.
			for rest := index; rest < len(tasks); rest++ {
				errors[rest] = err
			}
			break
		}

		select {
		case p.permits <- struct{}{}:
		case <-ctx.Done():
			for rest := index; rest < len(tasks); rest++ {
				errors[rest] = ctx.Err()
			}
			group.Wait()
			return errors
		}

		group.Add(1)
		go func(slot int, work Task) {
			defer group.Done()
			defer func() { <-p.permits }()

			errors[slot] = work(ctx)
		}(index, task)
	}

	group.Wait()

	return errors
}

// FirstError returns the first non-nil error from a batch.
func FirstError(errors []error) error {
	for _, err := range errors {
		if err != nil {
			return err
		}
	}
	return nil
}
