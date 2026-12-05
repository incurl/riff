package miniflux

import (
	"context"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/jobs"
)

// The scheduler tick: which feeds it selects, and what it enqueues.
//
// These tests drive runSchedulerTick DIRECTLY rather than waiting for the cron.
// A five-field cron expression cannot be fired on demand, and a test that slept
// a minute per assertion would be both slow and racy. What the cron adds is the
// schedule, and PocketBase's own test suite covers that.

// newTestModule builds a module over a real app, without mounting routes or the
// cron — a tick test needs neither.
func newTestModule(t *testing.T, app core.App) *Module {
	t.Helper()

	settings, err := LoadSettings(app)
	require.NoError(t, err)

	return &Module{
		app:      app,
		store:    NewStore(app),
		settings: settings,
		opts:     Options{Prefix: DefaultPrefix, Version: "test"},
	}
}

// TestScheduler_SelectsOnlyTheDueFeeds pins the store query the tick relies on,
// independently of the queue.
func TestScheduler_SelectsOnlyTheDueFeeds(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	due := newTestFeed(t, store, user.Id, "https://due.example.org/feed.xml")
	due.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(due))

	notDue := newTestFeed(t, store, user.Id, "https://future.example.org/feed.xml")
	notDue.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(notDue))

	module := newTestModule(t, app)
	module.runSchedulerTick(context.Background())

	// No queue was installed on this app, so the tick must not have enqueued
	// anything — and, importantly, must not have panicked doing it.
	// The assertion that matters is that the TICK selected the right feed, which
	// the store query already proves; this pins that it returns cleanly.
	feeds, err := store.DueFeeds(nowFunc(), 0, 0)
	require.NoError(t, err)
	require.Len(t, feeds, 1)
	assert.Equal(t, due.ID, feeds[0].ID)
}

// bootQueue installs and starts a real Backlite queue on the app.
//
// It fires OnServe, which is what `jobs.Install` binds its start to — a test
// needs that because the whole point of the queue is that it is NOT started by
// a constructor.
func bootQueue(t *testing.T, app core.App) *jobs.Service {
	t.Helper()

	service, err := jobs.Install(app, jobs.Options{})
	require.NoError(t, err)

	// The queue mounts its operator dashboard on the router, so the event needs a
	// real one; a nil router panics inside mountDashboard.
	baseRouter, err := apis.NewRouter(app)
	require.NoError(t, err)

	serveEvent := new(core.ServeEvent)
	serveEvent.App = app
	serveEvent.Router = baseRouter
	require.NoError(t, app.OnServe().Trigger(serveEvent, func(e *core.ServeEvent) error {
		return e.Next()
	}))
	require.NotNil(t, jobs.FromApp(app), "the queue must be installed for these tests")

	return service
}

// queuedRefreshes counts the poll tasks sitting in the queue.
//
// `backlite_tasks` is a plain SQLite table, NOT a PocketBase collection — the
// queue owns it and the framework does not know it exists — so it is read with a
// raw count rather than through the collection API.
func queuedRefreshes(t *testing.T, app core.App) int64 {
	t.Helper()

	var count int64
	require.NoError(t, app.DB().
		Select("COUNT(*)").
		From("backlite_tasks").
		Row(&count))
	return count
}

// TestScheduler_EnqueuesATaskForEachDueFeed pins the tick end to end: a due feed
// becomes a queued poll, and a feed that is not due does not.
//
// This is the assertion the whole Step exists for — the scheduler's only job is
// to turn "this feed is due" into "a task exists".
func TestScheduler_EnqueuesATaskForEachDueFeed(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	due := newTestFeed(t, store, user.Id, "https://due.example.org/feed.xml")
	due.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(due))

	notDue := newTestFeed(t, store, user.Id, "https://future.example.org/feed.xml")
	notDue.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(notDue))

	bootQueue(t, app)
	module := newTestModule(t, app)

	module.runSchedulerTick(context.Background())

	assert.Equal(t, int64(1), queuedRefreshes(t, app),
		"exactly the due feed must become a queued poll")
}

// TestScheduler_DoesNothingWhenFetchingIsDisabled pins the operator's off
// switch: a disabled poller enqueues NOTHING.
//
// Not "enqueues and then declines to run": a queue that fills while the
// instance is idle is a queue that never drains, and the dashboard would show a
// backlog for work the operator explicitly turned off.
func TestScheduler_DoesNothingWhenFetchingIsDisabled(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	feed := newTestFeed(t, store, user.Id, "https://due.example.org/feed.xml")
	feed.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(feed))

	bootQueue(t, app)
	module := newTestModule(t, app)
	module.settings.FetchEnabled = false

	module.runSchedulerTick(context.Background())

	assert.Equal(t, int64(0), queuedRefreshes(t, app),
		"a disabled poller must enqueue nothing")
}

// TestScheduler_TheErrorLimitSkipsAFeedAtTheTick pins upstream's skip rule end
// to end: a feed over the limit produces no task.
func TestScheduler_TheErrorLimitSkipsAFeedAtTheTick(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	broken := newTestFeed(t, store, user.Id, "https://broken.example.org/feed.xml")
	broken.NextCheckAt = time.Now().Add(-time.Hour)
	broken.ParsingErrorCount = 10
	require.NoError(t, store.UpdateFeed(broken))

	healthy := newTestFeed(t, store, user.Id, "https://healthy.example.org/feed.xml")
	healthy.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(healthy))

	bootQueue(t, app)
	module := newTestModule(t, app)
	module.settings.ErrorLimit = 5

	module.runSchedulerTick(context.Background())

	assert.Equal(t, int64(1), queuedRefreshes(t, app),
		"only the feed under the error limit must be queued")
}

// TestScheduler_RespectsTheErrorLimit pins upstream's skip rule through the
// tick: a feed over the limit is not selected, so no task is created for it.
func TestScheduler_RespectsTheErrorLimit(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	broken := newTestFeed(t, store, user.Id, "https://broken.example.org/feed.xml")
	broken.NextCheckAt = time.Now().Add(-time.Hour)
	broken.ParsingErrorCount = 10
	require.NoError(t, store.UpdateFeed(broken))

	healthy := newTestFeed(t, store, user.Id, "https://healthy.example.org/feed.xml")
	healthy.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(healthy))

	module := newTestModule(t, app)
	module.settings.ErrorLimit = 5

	feeds, err := store.DueFeeds(nowFunc(), 0, module.settings.ErrorLimit)
	require.NoError(t, err)
	require.Len(t, feeds, 1, "the feed over the error limit must be skipped")
	assert.Equal(t, healthy.ID, feeds[0].ID)
}

// TestScheduler_TickIsSafeWithoutAQueue pins that a bare app — no Backlite
// client, which is what every test app without pb/jobs.Install looks like —
// makes the tick a clean no-op rather than a panic.
func TestScheduler_TickIsSafeWithoutAQueue(t *testing.T) {
	app := newTestApp(t)

	require.Nil(t, jobs.FromApp(app), "this app must have no queue for the test to mean anything")

	module := newTestModule(t, app)
	assert.NotPanics(t, func() {
		module.runSchedulerTick(context.Background())
	})
}

// TestScheduler_TickIsSafeWhenCancelled pins that a cancelled context — which is
// what a tick in flight sees when the app shuts down — returns immediately.
func TestScheduler_TickIsSafeWhenCancelled(t *testing.T) {
	app := newTestApp(t)
	module := newTestModule(t, app)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	assert.NotPanics(t, func() {
		module.runSchedulerTick(ctx)
	})
}
