package inkos

import (
	"context"
	"log/slog"

	"github.com/incurl/riff/pb/inkos/core/reconstruct"
	"github.com/incurl/riff/pb/jobs"
)

// ReconstructionWorker reconstructs a book's state.
//
// It is handed to `jobs.Install` from main.go, which is the only place that
// knows both the module and the queue.
type ReconstructionWorker struct {
	module *Module
}

// ReconstructionWorker returns the worker that reconstructs books.
func (m *Module) ReconstructionWorker() *ReconstructionWorker {
	return &ReconstructionWorker{module: m}
}

// ReconstructBook reconstructs a book's state from its chapters.
//
// # IT GOES THROUGH THE SAME REDUCER
//
// The reconstruction's deltas are applied by `state.ApplyDelta`, exactly as a
// written chapter's delta is. That is what makes a reconstructed book
// indistinguishable from a written one — and what makes a re-run over an
// already-reconstructed book a refusal rather than a double application.
func (w *ReconstructionWorker) ReconstructBook(ctx context.Context, task jobs.InkOSReconstructionTask) error {
	module := w.module

	chapters, err := module.reconstructChapters(task.BookID)
	if err != nil {
		// The folder is derived from a record id, so an unresolvable one means
		// the record is gone: nothing to do, and not a queue failure.
		slog.Warn("inkos: the book no longer resolves", slog.String("book", task.BookID), slog.Any("error", err))
		return nil
	}

	if len(chapters) == 0 {
		slog.Info("inkos: the book has no chapters to reconstruct", slog.String("book", task.BookID))
		return nil
	}

	router := module.currentRouter()
	if router == nil {
		slog.Warn("inkos: no model is configured, so nothing can be reconstructed", slog.String("book", task.BookID))
		return nil
	}

	client, err := router.Client("default")
	if err != nil {
		return err
	}

	result, err := reconstruct.Reconstruct(ctx, reconstruct.NewLLMModel(client, 0), chapters)
	if err != nil {
		return err
	}

	applied, err := module.applyReconstruction(task.BookID, result.Deltas)
	if err != nil {
		return err
	}

	if err := module.writeReconstructionReport(task.BookID, &result.Report, result.Conflicts); err != nil {
		return err
	}

	slog.Info("inkos: the reconstruction finished",
		slog.String("book", task.BookID),
		slog.Int("chapters", result.Report.Chapters),
		slog.Int("facts", result.Report.Facts),
		slog.Int("hooks", result.Report.Hooks),
		slog.Int("conflicts", result.Report.Conflicts),
		slog.Int("applied_chapters", applied),
	)

	return nil
}

// enqueueReconstruction queues a book's reconstruction.
func (m *Module) enqueueReconstruction(bookID string) error {
	return jobs.EnqueueInkOSReconstruction(m.app, jobs.InkOSReconstructionTask{BookID: bookID})
}
