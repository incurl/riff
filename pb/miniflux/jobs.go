package miniflux

import (
	"context"
	"log/slog"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/reader/handler"
)

// The Backlite worker that polls feeds.
//
// # Why the queue and not a goroutine
//
// Miniflux runs its own `worker.Pool`: a fixed set of goroutines reading a
// channel that a scheduler tick fills. riff already HAS a durable queue
// (pb/jobs, one embedded Backlite client over PocketBase's own SQLite), and a
// second pool would be a second set of workers with a second lifecycle, a second
// shutdown path and a second way to lose a task. So a poll is a TASK: it is
// persisted before it runs, it survives a restart, it appears on the operator's
// queue dashboard, and it drains on the same graceful shutdown everything else
// uses.
//
// What stays Miniflux's is the SCHEDULE: which feed is due, and when it is due
// next, are columns on `miniflux_feeds` — `next_check_at` and the error count —
// so an operator can read them and the scheduler acts on them. The queue carries
// the work, not the policy.

// RefreshWorker polls a feed.
//
// It is the implementation of jobs.MinifluxRefreshWorker. The signature is the
// one the queue declares: an error means "the queue should record this", which
// is why a BROKEN FEED is not one — see RefreshFeed.
type RefreshWorker struct {
	store *Store
	opts  handler.Options
}

// NewRefreshWorker returns the worker for a module.
func (m *Module) NewRefreshWorker() *RefreshWorker {
	return &RefreshWorker{store: m.store, opts: m.handlerOptions()}
}

// RefreshFeed polls one feed.
//
// A MISSING FEED IS A CLEAN NO-OP. The task is enqueued after the feed row
// commits, and the reader may delete the feed before the worker runs; a task for
// a row that no longer exists has nothing to do, and reporting it as a failure
// would fill the failed-jobs list with ordinary deletions.
//
// A BROKEN FEED IS ALSO NOT AN ERROR HERE. handler.RefreshFeed already recorded
// the failure on the feed row (the message the reader sees, and the count that
// makes the scheduler skip a feed that keeps failing) and advanced its schedule.
// Returning the error as well would put the same feed in the failed list on
// every poll forever, which is a queue that never drains.
func (w *RefreshWorker) RefreshFeed(ctx context.Context, userID, feedID string, force bool) error {
	if err := ctx.Err(); err != nil {
		// The dispatcher is shutting down. Reporting it lets the queue release
		// the task rather than mark it done, so the next start re-runs it.
		return err
	}

	localizedError := handler.RefreshFeed(newRefreshStore(w.store), w.opts, userID, feedID, force)
	if localizedError == nil {
		return nil
	}

	// The failure has already been recorded on the feed row, which is what the
	// reader sees and what the scheduler acts on. What is left is the operator's
	// view, and a feed that is merely offline is an ordinary event — so it is a
	// warn with the feed id rather than an error in the queue.
	//
	// localizedError.Error() returns an error, not a string: the wrapper's
	// whole point is that its message is translated later, so the untranslated
	// cause is what a log can carry.
	message := ""
	if cause := localizedError.Error(); cause != nil {
		message = cause.Error()
	}
	warnFeedFailure(feedID, message)
	return nil
}

// warnFeedFailure records a poll failure in the instance's log.
//
// It goes to slog.Default() rather than app.Logger(), which is the same rule the
// attachment surface follows: PocketBase's own logger writes into `logs.db` and
// never reaches stdout, so a feed failure logged there would be invisible in
// `fly logs` — and the point of logging a broken feed is that an operator can
// see it.
//
// The feed id is logged as a STRING because that is what a record id is here;
// logging it as an int64 would not compile and, worse, a numeric conversion would
// put the wrong identifier in front of an operator.
func warnFeedFailure(feedID, message string) {
	slog.Warn("miniflux: the feed refresh failed",
		slog.String("feed_id", feedID),
		slog.String("error", message),
	)
}

// Module bundles the store, the settings and the worker so the rest of the
// package (the routes, the API, the status page) has one thing to hold.
//
// It is built once, on OnServe, because the app is not bootstrapped before that
// and a collection lookup would panic.
type Module struct {
	app   core.App
	store *Store
	// settings are the instance settings, read once per module build. A save
	// drops the cached row, and the next poll re-reads it — the worker builds
	// its options per run, so a change takes effect for the NEXT refresh rather
	// than only after a restart.
	settings Settings
	// opts are the mount options (the prefix and the reported version).
	opts Options
}

// Store exposes the module's store.
func (m *Module) Store() *Store { return m.store }

// Settings exposes the module's loaded settings.
func (m *Module) Settings() Settings { return m.settings }

// handlerOptions projects the module's settings onto the refresh path's
// options.
//
// The projection lives here rather than in the reader so the reader stays free
// of the settings shape: the reader declares what it needs, and this is the one
// place that knows how the instance's settings fill it.
func (m *Module) handlerOptions() handler.Options {
	return handler.Options{
		Polling: m.settings.PollingOptions(),

		HTTPClientUserAgent:   m.settings.UserAgent,
		HTTPClientTimeout:     m.settings.FetchTimeout,
		HTTPClientMaxBodySize: m.settings.MaxBodyBytes(),
		HTTPClientProxyURL:    m.settings.ProxyURL,

		AllowPrivateNetworks:  m.settings.AllowPrivateNetworks,
		AllowPrivateFeedProxy: m.settings.AllowPrivateFeedProxy,

		Sanitizer: handler.SanitizerOptions{
			YouTubeEmbedDomain:      m.settings.YouTubeEmbedDomain,
			InvidiousInstance:       m.settings.InvidiousInstance,
			YouTubeEmbedURLOverride: m.settings.YouTubeEmbedURLOverride,
		},

		RSSBridgeEnabled: m.settings.RSSBridgeEnabled,
		RSSBridgeURL:     m.settings.RSSBridgeURL,
		RSSBridgeToken:   m.settings.RSSBridgeToken,
	}
}
