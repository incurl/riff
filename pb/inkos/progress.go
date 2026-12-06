package inkos

import (
	"sync"

	"github.com/incurl/riff/pb/inkos/core/pipeline"
)

// subscriberBuffer is how many events a subscriber may fall behind before it starts
// losing progress reports.
//
// A progress stream is not a log: missing an intermediate "412 characters" is
// invisible, while a slow client that made the MODEL wait would be a real defect. So
// the buffer is small, and a full buffer DROPS.
const subscriberBuffer = 64

// progressBroker fans one book's run events out to its subscribers.
//
// # Why in memory, and why it is allowed to lose events
//
// A chapter runs for minutes; an operator watching it is on the same process. There
// is no second node to coordinate with (`pb/jobs` is one embedded queue on one
// SQLite file), so an in-memory fan-out is the whole requirement — no Redis, no
// table, nothing to expire.
//
// Losing an event is FINE and is the design: `publish` never blocks, because the
// caller is the goroutine feeding the model and a stalled observer would pace the
// generation. A client that has fallen behind misses progress COUNTS and still gets
// `run.finished`, which is the event it acts on.
type progressBroker struct {
	mutex       sync.Mutex
	subscribers map[string]map[chan pipeline.Event]struct{}
}

// newProgressBroker returns an empty broker.
func newProgressBroker() *progressBroker {
	return &progressBroker{subscribers: make(map[string]map[chan pipeline.Event]struct{})}
}

// subscribe registers a listener for one book and returns an unsubscribe function.
//
// The unsubscribe MUST be called (defer it): a leaked subscription is a channel
// nobody reads, and `publish` would keep trying to fill it.
func (b *progressBroker) subscribe(bookID string) (<-chan pipeline.Event, func()) {
	events := make(chan pipeline.Event, subscriberBuffer)

	b.mutex.Lock()
	if b.subscribers[bookID] == nil {
		b.subscribers[bookID] = make(map[chan pipeline.Event]struct{})
	}
	b.subscribers[bookID][events] = struct{}{}
	b.mutex.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mutex.Lock()
			delete(b.subscribers[bookID], events)
			if len(b.subscribers[bookID]) == 0 {
				delete(b.subscribers, bookID)
			}
			b.mutex.Unlock()

			// Closed after the removal, so a concurrent publish cannot send on a
			// closed channel: it looks the subscriber up under the same lock.
			close(events)
		})
	}

	return events, unsubscribe
}

// publish delivers an event to every listener, dropping when a buffer is full.
//
// It never blocks and never spawns a goroutine: the caller is the pipeline, and a
// goroutine per event on a 256 MB machine is a leak with extra steps.
func (b *progressBroker) publish(bookID string, event pipeline.Event) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	for subscriber := range b.subscribers[bookID] {
		select {
		case subscriber <- event:
		default:
			// The listener is behind. Progress counts are expendable; the run is not.
		}
	}
}

// subscriberCount reports how many listeners a book has, for the tests and for a
// status endpoint.
func (b *progressBroker) subscriberCount(bookID string) int {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	return len(b.subscribers[bookID])
}
