package inkos

import (
	"context"
	"log/slog"
	"time"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/llm"
	"github.com/incurl/riff/pb/inkos/core/pipeline"
	"github.com/incurl/riff/pb/inkos/core/state"
	"github.com/incurl/riff/pb/jobs"
)

// errNoModel is returned when a chapter is requested before any model is wired.
var errNoModel = pkgerrors.New("inkos: no model is configured, so no chapter can be written")

// ChapterWorker runs the pipeline on the background queue.
//
// # Why the pipeline runs here and nowhere else
//
// A chapter write is minutes of model calls. Running it inside an HTTP request
// would hold a connection open for the whole time — and on a 256 MB machine, one
// request per chapter is a memory profile nobody can reason about. The queue gives
// the run durability (a restart loses nothing), concurrency limits (Backlite's
// worker count, configured for the whole instance) and an operator surface.
//
// # The same code, whichever door the request came through
//
// This worker calls `pipeline.Runner.RunChapter`, and the HTTP route ENQUEUES a
// task rather than calling the runner itself. So a REST call, an MCP tool and any
// future CLI reach the SAME runner with the SAME core — which is the
// homomorphic-interface rule implemented by having exactly one place that runs a
// chapter.
type ChapterWorker struct {
	module *Module
}

// WriteChapter implements jobs.InkOSChapterWorker.
func (w *ChapterWorker) WriteChapter(ctx context.Context, task jobs.InkOSChapterTask) error {
	module := w.module

	store, err := module.stateStore(task.BookID)
	if err != nil {
		// The folder is derived from a record id, so an unresolvable one means the
		// record is gone: nothing to do, and not a queue failure.
		slog.Warn("inkos: the book no longer resolves", slog.String("book", task.BookID), slog.Any("error", err))
		return nil
	}

	runner, err := module.runnerFor(store, task.BookID)
	if err != nil {
		module.recordJob(task, "failed", 0, err, 0)
		return err
	}

	started := time.Now()
	result, runErr := runner.RunChapter(ctx, pipeline.Request{
		BookID:      task.BookID,
		Chapter:     task.Chapter,
		Brief:       task.Brief,
		TargetWords: task.TargetWords,
		StyleGuide:  module.styleGuideFor(task.BookID, task.StyleID),
	})
	elapsed := time.Since(started)

	if runErr != nil {
		module.recordJob(task, "failed", task.Chapter, runErr, elapsed)
		return runErr
	}

	// Observations are NOT a failure: the run completed. They belong on the job row,
	// which is where an author looks for "why was this chapter rewritten".
	status := "completed"
	if len(result.Observations) > 0 {
		status = "completed-with-observations"
	}
	// The prose is written to disk BEFORE the run is recorded. A chapter is minutes of
	// model work held only in memory at this point: if the write fails, returning the
	// error lets the queue retry, and a retried chapter is a nuisance while a silently
	// dropped one is the book losing a chapter it was told was written.
	if writeErr := module.writeChapter(task.BookID, result.Chapter, result.Content); writeErr != nil {
		module.recordJob(task, "failed", result.Chapter, writeErr, elapsed)

		return writeErr
	}

	module.recordRun(task, status, result, elapsed)

	slog.Info("inkos: chapter written",
		slog.String("book", task.BookID),
		slog.Int("chapter", result.Chapter),
		slog.Int("revisions", result.RevisionRounds),
		slog.Int("prompt_tokens", result.Usage.PromptTokens),
		slog.Int("completion_tokens", result.Usage.CompletionTokens),
	)

	return nil
}

// runnerFor builds a pipeline runner over a book's store.
//
// It is built per run rather than cached: the router caches its clients internally,
// so re-resolving costs a map lookup, while holding a runner per book would hold a
// reference to a folder an operator may have moved.
func (m *Module) runnerFor(store *state.Store, bookID string) (*pipeline.Runner, error) {
	router := m.currentRouter()
	if router == nil {
		return nil, errNoModel
	}

	clients := make(map[pipeline.Stage]llm.Client, len(pipeline.StageOrder))
	for _, stage := range pipeline.StageOrder {
		client, err := router.Client(string(stage))
		if err != nil {
			// A stage with no model is a configuration gap, and a run that silently
			// skipped it would produce a chapter with no settled truth. Refuse.
			return nil, pkgerrors.Wrapf(err, "inkos: the %s stage has no model", stage)
		}
		clients[stage] = client
	}

	stages := []pipeline.StageRunner{
		pipeline.NewPlanner(clients[pipeline.StagePlanner], m.opts.Instructions[pipeline.StagePlanner]),
		pipeline.NewComposer(clients[pipeline.StageComposer], m.opts.Instructions[pipeline.StageComposer]),
		pipeline.NewWriter(clients[pipeline.StageWriter], m.opts.Instructions[pipeline.StageWriter]),
		pipeline.NewSettler(clients[pipeline.StageSettler], m.opts.Instructions[pipeline.StageSettler]),
		pipeline.NewAuditor(clients[pipeline.StageAuditor], m.opts.Instructions[pipeline.StageAuditor]),
		pipeline.NewReviser(clients[pipeline.StageReviser], m.opts.Instructions[pipeline.StageReviser]),
	}

	return pipeline.New(store, pipeline.Options{
		MaxRevisionRounds: m.opts.MaxRevisionRounds,
		// The run's events go to whoever is watching this book. The broker drops when
		// a listener is behind, so this never paces the model.
		Observer: func(event pipeline.Event) { m.progress.publish(bookID, event) },
	}, stages...)
}

// recordJob writes a failure row about one run.
func (m *Module) recordJob(task jobs.InkOSChapterTask, status string, chapter int, jobErr error, elapsed time.Duration) {
	m.recordRow(task, status, chapter, jobErr, elapsed, pipeline.Result{})
}

// recordRun writes a completed run's row, including what it cost.
func (m *Module) recordRun(task jobs.InkOSChapterTask, status string, result pipeline.Result, elapsed time.Duration) {
	m.recordRow(task, status, result.Chapter, nil, elapsed, result)
}

// recordRow writes the operational row.
//
// # It is bookkeeping, and it is allowed to fail quietly
//
// A missing telemetry row must never fail a chapter that was written: the truth is
// in the book's files, and the row is the operator's convenience. The failure is
// logged, not returned.
func (m *Module) recordRow(
	task jobs.InkOSChapterTask,
	status string,
	chapter int,
	jobErr error,
	elapsed time.Duration,
	result pipeline.Result,
) {
	collection, err := m.app.FindCachedCollectionByNameOrId(collectionJobs)
	if err != nil {
		return
	}

	record := core.NewRecord(collection)
	record.Set("book_id", task.BookID)
	record.Set("stage", "pipeline")
	record.Set("status", status)
	record.Set("chapter", chapter)
	record.Set("duration_ms", elapsed.Milliseconds())
	record.Set("prompt_tokens", result.Usage.PromptTokens)
	record.Set("completion_tokens", result.Usage.CompletionTokens)
	if jobErr != nil {
		record.Set("error", jobErr.Error())
	}

	if saveErr := m.app.Save(record); saveErr != nil {
		slog.Warn("inkos: could not record the job row",
			slog.String("book", task.BookID), slog.Any("error", saveErr))
	}
}
