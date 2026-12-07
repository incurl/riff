package jobs

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"github.com/mikestefanello/backlite"
	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// storeKey is the app.Store() key the per-app service lives under.
//
// The service is per app, not package-level, for the reason every other
// background worker in this repository is: a package-level client would be
// started by one app and stopped by another, and a test that boots two apps
// at once would have them share one dispatcher.
const storeKey = "riff.jobs"

// releaseAfter is how long a claimed task may stay claimed before the queue
// presumes its worker died and hands the task back.
//
// It must be comfortably larger than the longest per-task timeout (60 s), and it
// is also what the queue dashboard and the stats endpoint mean by "reserved", so
// all three agree on what "running" is.
const releaseAfter = 10 * time.Minute

// defaultWorkers is the pool size when the operator does not choose one.
//
// The workloads are I/O bound (SMTP, HTTP, a disk read), so a handful of
// workers keeps a slow receiver from delaying an email without opening a
// connection per job. Four is enough for a medium-scale forum and keeps the
// SQLite write contention — every worker claims its task in its own
// transaction — narrow.
const defaultWorkers = 4

// Options configures the queue.
type Options struct {
	// BasePath is the module path the dashboard is mounted beneath. Defaults
	// to "/forum". The dashboard itself is served at BasePath + "/queue".
	BasePath string
	// Workers are the implementations of the four task kinds. A nil
	// implementation turns its queue into a no-op task: the task is acked
	// without doing anything, which is what a test app wants and what a
	// partially configured instance must not crash on.
	Workers Workers
	// NumWorkers is the size of the worker pool. Defaults to 4.
	NumWorkers int
	// Logger records the queue's lifecycle and every failed execution.
	// Defaults to the standard logger.
	Logger *slog.Logger
}

// Service owns the Backlite client and its dispatcher goroutines.
//
// It is created by [Install] and reachable from anywhere through
// [FromApp]; the enqueue helpers ([EnqueueEmail] and friends) do that lookup
// for their callers.
type Service struct {
	// app is the PocketBase app the queue belongs to.
	app core.App
	// logger records the queue's activity.
	logger *slog.Logger

	// mu guards the fields below: an enqueue from a request goroutine races
	// the teardown that runs on the shutdown hook.
	mu sync.Mutex
	// client is the running Backlite client, nil before Start and after Stop.
	client *backlite.Client
	// cancel stops the dispatcher's own context.
	cancel context.CancelFunc
	// started reports whether the dispatcher is running.
	started bool
	// paused holds the queue names the operator has paused, matched
	// exactly, plus `PausedAll` for "every queue". It lives in memory and is
	// replayed from the setting at boot: the dispatcher is what consults it,
	// and the setting is the durable copy.
	paused []string
}

// Install binds the queue to an app.
//
// The schema is created and the dispatcher started on `OnServe` rather than
// here: the app is not bootstrapped yet, so the database handle may not exist
// and its collections are not loaded. The stop is bound to BOTH
// `OnBootstrapClear` and `OnTerminate`, because a test's cleanup triggers only
// the former (see AGENTS.md's teardown notes).
func Install(app core.App, opts Options) (*Service, error) {
	if app == nil {
		return nil, errors.New("jobs: nil app")
	}

	if opts.BasePath == "" {
		opts.BasePath = "/forum"
	}
	if opts.NumWorkers <= 0 {
		opts.NumWorkers = defaultWorkers
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	service := &Service{app: app, logger: opts.Logger}
	app.Store().Set(storeKey, service)

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := service.start(opts); err != nil {
			return err
		}
		service.mountDashboard(e.Router, opts)
		return e.Next()
	})

	app.OnBootstrapClear().BindFunc(func(e *core.BootstrapEvent) error {
		service.stop()
		return e.Next()
	})

	app.OnTerminate().BindFunc(func(e *core.TerminateEvent) error {
		service.stop()
		return e.Next()
	})

	return service, nil
}

// FromApp returns the app's queue, or nil when none was installed.
//
// A nil answer is the "this app does not run background work" state — a unit
// test that boots a bare app, for instance. The enqueue helpers treat it as a
// clean no-op so a test never has to install four workers to save a memo.
func FromApp(app core.App) *Service {
	if app == nil {
		return nil
	}
	service, ok := app.Store().Get(storeKey).(*Service)
	if !ok {
		return nil
	}
	return service
}

// start creates the schema, registers the queues and starts the dispatcher.
func (s *Service) start(opts Options) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.started {
		return nil
	}

	// The defaults are applied here as well as in Install, because the start
	// is also reachable directly (a test does that to run the queue without
	// binding a listener) and Backlite rejects a zero worker count.
	if opts.NumWorkers <= 0 {
		opts.NumWorkers = defaultWorkers
	}
	if opts.Logger == nil {
		opts.Logger = s.logger
	}

	db := s.sqlDB()
	if db == nil {
		return errors.New("jobs: the app has no database handle")
	}

	client, err := backlite.NewClient(backlite.ClientConfig{
		DB:     db,
		Logger: loggerAdapter{logger: opts.Logger},
		// A task still claimed after this long is presumed lost (the process
		// died mid-execution) and is handed back to the queue.
		ReleaseAfter: releaseAfter,
		// Finished tasks are deleted after their retention window. The
		// interval is the sweep's cadence, not a poll of the queue.
		CleanupInterval: 10 * time.Minute,
		NumWorkers:      opts.NumWorkers,
	})
	if err != nil {
		return errors.Wrap(err, "jobs: could not create the queue client")
	}

	// The schema is idempotent (every statement is CREATE ... IF NOT EXISTS),
	// so a restart over an existing database is a no-op.
	if err := client.Install(); err != nil {
		return errors.Wrap(err, "jobs: could not install the queue schema")
	}

	// Every queue starts by asking whether it is PAUSED.
	//
	// The check lives here, in the one place the four processors are built,
	// rather than in each task: a pause is a property of the queue, not of the
	// work, and a queue added later must inherit it without remembering to.
	// `holdIfPaused` re-queues the task with a wait and reports success, so a
	// paused queue spends no attempt and loses nothing.
	workers := opts.Workers
	client.Register(backlite.NewQueue[EmailTask](func(ctx context.Context, task EmailTask) error {
		if held, err := s.holdIfPaused(QueueEmail, task); held || err != nil {
			return err
		}
		return runEmail(ctx, workers.Email, task)
	}))
	client.Register(backlite.NewQueue[WebhookTask](func(ctx context.Context, task WebhookTask) error {
		if held, err := s.holdIfPaused(QueueWebhook, task); held || err != nil {
			return err
		}
		return runWebhook(ctx, s.app, workers.Webhook, task)
	}))
	client.Register(backlite.NewQueue[MemoLinksTask](func(ctx context.Context, task MemoLinksTask) error {
		if held, err := s.holdIfPaused(QueueMemoLinks, task); held || err != nil {
			return err
		}
		return runMemoLinks(ctx, workers.MemoLinks, task)
	}))
	client.Register(backlite.NewQueue[MotionMediaTask](func(ctx context.Context, task MotionMediaTask) error {
		if held, err := s.holdIfPaused(QueueMotionMedia, task); held || err != nil {
			return err
		}
		return runMotionMedia(ctx, workers.MotionMedia, task)
	}))
	client.Register(backlite.NewQueue[MinifluxRefreshTask](func(ctx context.Context, task MinifluxRefreshTask) error {
		if held, err := s.holdIfPaused(QueueMinifluxRefresh, task); held || err != nil {
			return err
		}
		return runMinifluxRefresh(ctx, workers.MinifluxRefresh, task)
	}))
	client.Register(backlite.NewQueue[InkOSChapterTask](func(ctx context.Context, task InkOSChapterTask) error {
		if held, err := s.holdIfPaused(QueueInkOSChapter, task); held || err != nil {
			return err
		}
		return runInkOSChapter(ctx, workers.InkOSChapter, task)
	}))
	client.Register(backlite.NewQueue[InkOSTranslationTask](func(ctx context.Context, task InkOSTranslationTask) error {
		if held, err := s.holdIfPaused(QueueInkOSTranslation, task); held || err != nil {
			return err
		}
		return runInkOSTranslation(ctx, workers.InkOSTranslation, task)
	}))
	client.Register(backlite.NewQueue[InkOSReconstructionTask](func(ctx context.Context, task InkOSReconstructionTask) error {
		if held, err := s.holdIfPaused(QueueInkOSReconstruction, task); held || err != nil {
			return err
		}
		return runInkOSReconstruction(ctx, workers.InkOSReconstruction, task)
	}))

	ctx, cancel := context.WithCancel(context.Background())
	client.Start(ctx)

	s.client = client
	s.cancel = cancel
	s.started = true

	s.logger.Info("jobs: the background queue started", slog.Int("workers", opts.NumWorkers))

	return nil
}

// stop drains the dispatcher and stops its goroutines.
//
// The graceful stop happens FIRST and the context cancel second: `Stop` waits
// for the in-flight tasks to finish, and cancelling first would abandon a task
// midway (Backlite would then release it for another attempt).
func (s *Service) stop() {
	s.mu.Lock()
	client, cancel := s.client, s.cancel
	s.client, s.cancel, s.started = nil, nil, false
	s.mu.Unlock()

	if client == nil {
		return
	}

	ctx, done := context.WithTimeout(context.Background(), 15*time.Second)
	defer done()

	if !client.Stop(ctx) {
		s.logger.Warn("jobs: the background queue did not drain before the shutdown timeout")
	}
	if cancel != nil {
		cancel()
	}

	s.logger.Info("jobs: the background queue stopped")
}

// sqlDB returns the raw database handle Backlite needs.
//
// Backlite talks to `database/sql` directly rather than through dbx, and
// PocketBase's builder is a `*dbx.DB` whose `DB()` method exposes the pool.
// The CONCURRENT pool is the right one: a worker runs outside the request's
// transaction and must not be pinned to the app's single write connection.
func (s *Service) sqlDB() *sql.DB {
	builder := s.app.ConcurrentDB()
	if builder == nil {
		return nil
	}
	db, ok := builder.(*dbx.DB)
	if !ok {
		return nil
	}
	return db.DB()
}

// Enqueue adds one task and wakes the dispatcher.
//
// The task is inserted in its own transaction (see the package doc: a
// PocketBase transaction's `*sql.Tx` is not reachable), and `Notify` is called
// only after the insert returns — that is what keeps the dispatcher from
// sleeping through a task that was committed a moment later.
//
// Returns the task's id, or an empty id when the app runs no queue.
func (s *Service) Enqueue(task backlite.Task) (string, error) {
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()

	if client == nil {
		return "", nil
	}

	ids, err := client.Add(task).Save()
	if err != nil {
		return "", errors.Wrap(err, "jobs: could not enqueue the task")
	}

	client.Notify()

	if len(ids) == 0 {
		return "", nil
	}
	return ids[0], nil
}

// Status reports a task's state, for a caller that wants to follow one.
func (s *Service) Status(ctx context.Context, taskID string) (backlite.TaskStatus, error) {
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()

	if client == nil {
		return backlite.TaskStatusNotFound, nil
	}
	return client.Status(ctx, taskID)
}

// reschedule queues a task to run after a delay.
//
// It is the self-scheduling half of a worker that owns its own retry
// schedule (the webhook deliveries). A no-op when the queue is not running.
func (s *Service) reschedule(task backlite.Task, wait time.Duration) error {
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()

	if client == nil {
		return nil
	}

	if _, err := client.Add(task).Wait(wait).Save(); err != nil {
		return errors.Wrap(err, "jobs: could not reschedule the task")
	}

	client.Notify()

	return nil
}

// loggerAdapter bridges slog onto Backlite's two-method Logger.
type loggerAdapter struct {
	logger *slog.Logger
}

// Info logs an informational message.
func (l loggerAdapter) Info(message string, params ...any) {
	l.logger.Info(message, params...)
}

// Error logs an error message.
func (l loggerAdapter) Error(message string, params ...any) {
	l.logger.Error(message, params...)
}
