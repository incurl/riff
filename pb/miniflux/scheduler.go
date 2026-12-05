package miniflux

import (
	"context"
	"log/slog"
	"sync"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/jobs"
)

// The feed scheduler: which feeds are due, and when the next scan runs.
//
// # It is a PocketBase cron job, not a goroutine
//
// Upstream's scheduler is a `time.Tick` loop that pushes jobs into a channel. A
// goroutine of the module's own would need its own shutdown channel, its own
// wait group and its own teardown hooks — the class of bug AGENTS.md documents
// at length — and it would not survive a restart, so a feed that was due during
// a deploy would wait for the next tick.
//
// PocketBase's cron starts on `OnServe` and stops on `OnBootstrapClear`
// (`core/base.go`), which is already correct, and riff uses it elsewhere
// (pb/hooks/scheduler.go, the forum's plugin cron tasks, the sitemap rebuild).
//
// # What a tick does
//
// It selects the feeds whose `next_check_at` has passed — oldest first, skipping
// disabled feeds and skipping any feed over the operator's error limit — and
// ENQUEUES one Backlite task per feed. It does no fetching itself: the work is
// the queue's, so a slow feed delays neither the scan nor the other feeds.
//
// Upstream's `batchBuilder` is the model, clause for clause:
//
//   - `disabled IS false`;
//   - `next_check_at < now()`;
//   - `parsing_error_count < errorLimit` (the SKIP, not a de-prioritisation);
//   - `ORDER BY next_check_at ASC`;
//   - a batch limit, so one tick cannot enqueue the whole table.

// schedulerJobID is the cron job's id.
//
// PocketBase keys its jobs by id, so re-registering replaces the previous one
// rather than adding a second schedule.
const schedulerJobID = "riffMinifluxFeedScheduler"

// schedulerInstallKey records that the cron job has been added for this app, so
// a module built twice does not add it twice.
const schedulerInstallKey = "riff.miniflux.scheduler_installed"

// installScheduler adds the cron job.
//
// The schedule is every minute, which is the finest granularity a five-field cron
// expression can express and is cheap: a tick with nothing due is one indexed
// query. The per-feed interval decides when a feed is actually polled, so a
// minute-long scan cadence does not mean a minute-long polling cadence.
func (m *Module) installScheduler() error {
	// Bind once per app: a second call replaces the job, which is harmless, but
	// doing it on every mount would make the job's identity depend on the mount
	// count.
	installed := false
	m.app.Store().GetOrSet(schedulerInstallKey, func() any {
		installed = true
		return true
	})
	if !installed {
		return nil
	}

	err := m.app.Cron().Add(schedulerJobID, "* * * * *", func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				// The scheduler runs a due job in a goroutine nobody joins
				// (`routine.FireAndForget`), so a tick that lands while the app is
				// shutting down panics on a closed database. An uncaught panic
				// there takes the host process down, which is the one thing a
				// background scan must never do.
				slog.Warn("miniflux: the scheduler tick panicked; the app is probably shutting down",
					slog.Any("panic", recovered),
				)
			}
		}()
		m.runSchedulerTick(context.Background())
	})
	if err != nil {
		return pkgerrors.Wrap(err, "miniflux: could not install the feed scheduler")
	}

	return nil
}

// runSchedulerTick enqueues one poll per due feed.
//
// It is exported to the package (not to callers) because the tests drive it
// directly: a cron expression cannot be fired on demand, and waiting a minute
// per assertion is not a test.
func (m *Module) runSchedulerTick(ctx context.Context) {
	if err := ctx.Err(); err != nil {
		return
	}

	// The operator's off switch. Checked HERE rather than in the worker so no
	// task is enqueued at all: a disabled poller that still filled the queue
	// would be a queue that grows forever while the instance is idle.
	if !m.settings.FetchEnabled {
		return
	}

	// A queue that is not running means the app is not serving (a bare test
	// app), so there is nowhere for the task to go and nothing to do.
	if jobs.FromApp(m.app) == nil {
		return
	}

	feeds, err := m.store.DueFeeds(nowFunc(), m.settings.BatchSize, m.settings.ErrorLimit)
	if err != nil {
		slog.Warn("miniflux: could not read the due feeds", slog.Any("error", err))
		return
	}

	if len(feeds) == 0 {
		return
	}

	var (
		wg       sync.WaitGroup
		enqueued int
		mu       sync.Mutex
	)

	for _, feed := range feeds {
		feedID, userID := feed.ID, feed.UserID
		wg.Go(func() {
			if err := jobs.EnqueueMinifluxRefresh(m.app, userID, feedID, false); err != nil {
				slog.Warn("miniflux: could not enqueue a feed poll",
					slog.String("feed_id", feedID),
					slog.Any("error", err),
				)
				return
			}
			mu.Lock()
			enqueued++
			mu.Unlock()
		})
	}

	wg.Wait()

	slog.Debug("miniflux: the scheduler enqueued feed polls",
		slog.Int("due", len(feeds)),
		slog.Int("enqueued", enqueued),
	)
}
