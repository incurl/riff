package inkos

import (
	"context"
	"log/slog"

	"github.com/incurl/riff/pb/inkos/core/translation"
	"github.com/incurl/riff/pb/jobs"
)

// TranslationWorker translates a book.
//
// It is handed to `jobs.Install` from main.go, which is the only place that knows
// both the module and the queue — the same arrangement the chapter worker uses.
type TranslationWorker struct {
	module *Module
}

// TranslationWorker returns the worker that translates books.
func (m *Module) TranslationWorker() *TranslationWorker {
	return &TranslationWorker{module: m}
}

// TranslateBook translates a book's project.
//
// # IT RESUMES, SO A FAILED RUN IS NOT LOST
//
// The run writes each finished segment to disk before the next batch, so this
// continues from wherever the last run stopped. A provider that is down for an
// hour costs one failed task, not the whole book.
func (w *TranslationWorker) TranslateBook(ctx context.Context, task jobs.InkOSTranslationTask) error {
	module := w.module

	store, err := module.translationStore(task.BookID)
	if err != nil {
		// The folder is derived from a record id, so an unresolvable one means the
		// record is gone: nothing to do, and not a queue failure.
		slog.Warn("inkos: the book no longer resolves", slog.String("book", task.BookID), slog.Any("error", err))
		return nil
	}

	manifest, err := store.LoadManifest(ctx, task.BookID)
	if err != nil {
		// No project: the caller enqueued a translation for a book that has none.
		// That is a state, not a failure.
		slog.Info("inkos: the book has no translation project", slog.String("book", task.BookID))
		return nil //nolint:nilerr // an absent project is a state, not a failure
	}

	router := module.currentRouter()
	if router == nil {
		slog.Warn("inkos: no model is configured, so nothing can be translated", slog.String("book", task.BookID))
		return nil
	}

	client, err := router.Client("default")
	if err != nil {
		return err
	}

	result, err := translation.Run(ctx, store, task.BookID, translation.RunOptions{
		Model: translation.NewLLMModel(client, 0),
	})
	if err != nil {
		return err
	}

	slog.Info("inkos: translation finished",
		slog.String("book", task.BookID),
		slog.Int("translated_segments", result.TranslatedSegments),
		slog.Int("reviewed_chapters", result.ReviewedChapters),
		slog.String("target_language", manifest.TargetLanguage))

	return nil
}

// enqueueTranslation queues a book's translation.
func (m *Module) enqueueTranslation(bookID string) error {
	return jobs.EnqueueInkOSTranslation(m.app, jobs.InkOSTranslationTask{BookID: bookID})
}
