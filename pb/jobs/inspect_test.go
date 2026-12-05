package jobs

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The queue's operator surface: the counts, the failed list, retry/delete and
// the pause.
//
// These are the shapes upstream Flarum's admin application reads, so the tests
// assert the SHAPE (the names in the JSON tags travel to a vendored component)
// and the behaviour the panel promises: a retry re-queues the same task, a delete
// forgets it, and a pause holds work without losing it.

// TestQueueNames_AreTheTaskKinds pins the published list.
//
// The list is the pause switch's source: a queue missing from it is a queue the
// operator cannot hold, so adding a task kind means adding it here — which is
// what this test makes visible rather than silent.
func TestQueueNames_AreTheTaskKinds(t *testing.T) {
	assert.Equal(t, []string{
		QueueEmail,
		QueueWebhook,
		QueueMemoLinks,
		QueueMotionMedia,
		QueueMinifluxRefresh,
	}, QueueNames())
}

// TestStats_CountIFreshQueueAndTheFourNames pins the widget's empty state.
//
// The four names are published even when nothing is queued, because the panel
// renders a pause switch per name: an empty map would render a panel with no
// controls at all.
func TestStats_CountAFreshQueue(t *testing.T) {
	service := newQueueApp(t, Workers{})

	stats, err := service.Stats()
	require.NoError(t, err)

	assert.Equal(t, 0, stats.Totals.Pending)
	assert.Equal(t, 0, stats.Totals.Reserved)
	assert.Equal(t, 0, stats.Totals.Failed)

	for _, name := range QueueNames() {
		assert.Contains(t, stats.Queues, name)
	}
}

// TestStats_CountAPendingTask pins the pending count, which is what the widget's
// first tile means.
func TestStats_CountAPendingTask(t *testing.T) {
	// A worker that blocks keeps the task pending long enough to count it,
	// and a paused queue is simpler still: the hold re-queues it with a wait.
	service := newQueueApp(t, Workers{})
	service.SetPaused([]string{PausedAll})

	_, err := service.Enqueue(EmailTask{NotificationID: "notification1", Collection: "notifications"})
	require.NoError(t, err)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		stats, err := service.Stats()
		require.NoError(t, err)
		if stats.Totals.Pending == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	stats, err := service.Stats()
	require.NoError(t, err)
	t.Fatalf("the held task must stay pending: %+v", stats)
}

// insertFailedRow writes a failed task straight into Backlite's completed table.
//
// It is a FIXTURE rather than a real failure on purpose: the email queue retries
// five times with a one-minute backoff, so producing a genuinely exhausted task
// would take minutes. The row shape is Backlite's, and the retry path only reads
// `queue` and `task` from it — which is exactly what this pins.
func insertFailedRow(t *testing.T, service *Service, queue string, payload any, exception string) string {
	t.Helper()

	document, err := json.Marshal(payload)
	require.NoError(t, err)

	id := "failed-" + queue
	nowSec := time.Now().Unix()

	_, err = service.sqlDB().Exec(`INSERT INTO backlite_tasks_completed
		(id, created_at, queue, last_executed_at, attempts, succeeded, task, error)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?)`, id, nowSec, queue, nowSec, 1, document, exception)
	require.NoError(t, err)

	return id
}

// TestFailedJobs_RetryAndForget pin the two verbs the panel offers.
//
// A retry must RE-QUEUE THE SAME TASK — the payload is read back from the
// completed row, which Backlite retains for the tasks that failed — and a delete
// must forget it without re-queueing anything.
func TestFailedJobs_RetryAndForget(t *testing.T) {
	calls := &atomic.Int32{}

	worker := Workers{Email: emailWorkerFunc(func(context.Context, string, string) error {
		calls.Add(1)
		return nil
	})}

	service := newQueueApp(t, worker)

	id := insertFailedRow(t, service, QueueEmail, EmailTask{NotificationID: "notification1", Collection: "notifications"}, "the relay refused the message")

	failed, err := service.FailedJobs()
	require.NoError(t, err)
	require.Len(t, failed, 1)

	assert.Equal(t, QueueEmail, failed[0].Queue)
	assert.Equal(t, QueueEmail, failed[0].Name, "the name is the queue: the payload carries no class name")
	assert.Equal(t, ConnectionName, failed[0].Connection)
	assert.Contains(t, failed[0].Exception, "the relay refused")
	assert.NotEmpty(t, failed[0].FailedAt)

	stats, err := service.Stats()
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Totals.Failed)

	// Retry: the task is queued again and the failure is forgotten.
	require.NoError(t, service.RetryFailed(id))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	assert.Equal(t, int32(1), calls.Load(), "a retry must run the task again")

	failed, err = service.FailedJobs()
	require.NoError(t, err)
	assert.Empty(t, failed, "a retry must forget the failure it replayed")

	// Delete: a second fixture is forgotten without running anything.
	id = insertFailedRow(t, service, QueueEmail, EmailTask{NotificationID: "notification2", Collection: "notifications"}, "refused again")

	require.NoError(t, service.DeleteFailed(id))

	failed, err = service.FailedJobs()
	require.NoError(t, err)
	assert.Empty(t, failed, "a delete must forget the failure")

	// A row that is gone is a typed error, not a silent success: the panel
	// asked for one record and it no longer exists.
	require.ErrorIs(t, service.DeleteFailed("missing"), ErrFailedTaskNotFound)
	require.ErrorIs(t, service.RetryFailed("missing"), ErrFailedTaskNotFound)
}

// TestPause_HoldsWorkWithoutLosingIt pins the pause.
//
// The worker must not run while the queue is paused, the task must stay queued,
// and resuming must deliver it — promptly, without waiting out the hold delay.
func TestPause_HoldsWorkWithoutLosingIt(t *testing.T) {
	calls := &atomic.Int32{}

	worker := Workers{Email: emailWorkerFunc(func(context.Context, string, string) error {
		calls.Add(1)
		return nil
	})}

	service := newQueueApp(t, worker)

	service.SetPaused([]string{QueueEmail})
	assert.Equal(t, []string{QueueEmail}, service.Paused())

	_, err := service.Enqueue(EmailTask{NotificationID: "notification1", Collection: "notifications"})
	require.NoError(t, err)

	// Give the dispatcher a moment to pick the task up; it must hold it, not
	// run it.
	time.Sleep(500 * time.Millisecond)
	assert.Zero(t, calls.Load(), "a paused queue must not run its tasks")

	stats, err := service.Stats()
	require.NoError(t, err)
	assert.Equal(t, 1, stats.Totals.Pending, "a held task stays queued")
	assert.Equal(t, 0, stats.Totals.Failed, "a hold must not spend an attempt")

	// Resume: the held task is released and runs without the operator waiting
	// out the hold delay.
	service.SetPaused(nil)
	assert.Empty(t, service.Paused())

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	assert.Equal(t, int32(1), calls.Load(), "a resume must deliver the held task")
}

// TestPause_AllQueues pins upstream's `*` spelling.
func TestPause_AllQueues(t *testing.T) {
	service := newQueueApp(t, Workers{})

	service.SetPaused([]string{PausedAll})
	assert.True(t, service.isPaused(QueueEmail))
	assert.True(t, service.isPaused(QueueWebhook))

	service.SetPaused(nil)
	assert.False(t, service.isPaused(QueueEmail))
}
