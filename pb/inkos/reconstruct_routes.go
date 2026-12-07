package inkos

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/reconstruct"
	"github.com/incurl/riff/pb/inkos/core/state"
	"github.com/incurl/riff/pb/jobs"
)

// reconstructManuscriptHandler reconstructs a book's state from its chapters.
//
// # IT IS ENQUEUED, NOT RUN INLINE
//
// A reconstruction is a model call per chapter, so it goes on the instance's
// Backlite queue — the same queue the chapter writes and the translations use,
// and for the same reason: holding a request open for a book-long job is how a
// small machine stops answering.
//
// The reconstruction is idempotent in the way that matters: it applies its
// deltas through the SAME reducer the pipeline uses, and the reducer refuses a
// delta for a chapter that is not exactly one past the last applied one. So a
// re-run over an already-reconstructed book is refused rather than applied
// twice.
func (m *Module) reconstructManuscriptHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	// The manuscript comes FIRST: a book with no chapters has nothing to
	// reconstruct, and that is a more specific answer than "no model" or "no
	// queue" — the caller asked to reconstruct a manuscript, and there is no
	// manuscript.
	chapters, readErr := m.readChapters(record.Id)
	if readErr != nil {
		return e.InternalServerError("could not read the book's chapters", readErr)
	}

	if len(chapters) == 0 {
		return e.BadRequestError("the book has no chapters to reconstruct", nil)
	}

	if !m.HasModel() {
		return unavailable(e, "no model is configured, so nothing can be reconstructed")
	}

	if jobs.FromApp(m.app) == nil {
		return unavailable(e, "the background queue is not running")
	}

	if err := m.enqueueReconstruction(record.Id); err != nil {
		return e.InternalServerError("could not enqueue the reconstruction", err)
	}

	return e.JSON(http.StatusAccepted, map[string]any{
		"status":   "queued",
		"book_id":  record.Id,
		"chapters": len(chapters),
	})
}

// reconstructReportHandler reports a book's reconstruction.
//
// The report is the operator's summary: what was reconstructed, what was left
// uncertain, and where the book may safely continue.
func (m *Module) reconstructReportHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	report, readErr := m.readReconstructionReport(record.Id)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			// No report: the book has not been reconstructed. That is a state,
			// not an error.
			return e.JSON(http.StatusOK, map[string]any{
				"reconstructed": false,
				"report":        nil,
			})
		}

		return e.InternalServerError("could not read the reconstruction report", readErr)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"reconstructed": true,
		"report":        report,
	})
}

// reconstructionReportPath is where a book's reconstruction report lives.
func (m *Module) reconstructionReportPath(bookID string) (string, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return "", err
	}

	return filepath.Join(directory, "reconstruction.json"), nil
}

// readReconstructionReport reads a book's reconstruction report.
func (m *Module) readReconstructionReport(bookID string) (*reconstruct.Report, error) {
	path, err := m.reconstructionReportPath(bookID)
	if err != nil {
		return nil, err
	}

	content, readErr := os.ReadFile(path)
	if readErr != nil {
		// The error is returned UNWRAPPED, because the caller asks whether the
		// report is ABSENT — and a wrapped error would hide that answer.
		return nil, readErr
	}

	// The file holds the report AND the conflicts, so it is decoded into the
	// envelope it was written in — decoding the report alone would read the
	// envelope's keys as the report's, and every field would be empty.
	var envelope struct {
		Report    reconstruct.Report     `json:"report"`
		Conflicts []reconstruct.Conflict `json:"conflicts"`
	}

	if err := json.Unmarshal(content, &envelope); err != nil {
		return nil, pkgerrors.Wrap(err, "inkos: the reconstruction report does not decode")
	}

	return &envelope.Report, nil
}

// reconstructChapters reads a book's chapters for a reconstruction.
//
// The chapters come from the book's own folder, in file-name order, and the
// number in the name IS the chapter's number.
func (m *Module) reconstructChapters(bookID string) ([]reconstruct.Chapter, error) {
	stored, err := m.readChapters(bookID)
	if err != nil {
		return nil, err
	}

	chapters := make([]reconstruct.Chapter, 0, len(stored))
	for _, chapter := range stored {
		title := chapter.Title
		if title == "" {
			title = "Chapter " + strconv.Itoa(chapter.Number)
		}

		chapters = append(chapters, reconstruct.Chapter{
			Number: chapter.Number,
			Title:  title,
			Text:   chapter.Body,
		})
	}

	// The order is the reading order, and the reconstruction's conflicts depend
	// on it: a fact chapter nine contradicts is a conflict only if chapter one
	// established it.
	slices.SortFunc(chapters, func(a, b reconstruct.Chapter) int {
		return a.Number - b.Number
	})

	return chapters, nil
}

// applyReconstruction applies a reconstruction's deltas to a book's state.
//
// It goes through the SAME reducer the pipeline uses, so a reconstructed book
// is indistinguishable from a written one — and a delta for a chapter the
// reducer refuses is a refusal, not a silent skip.
func (m *Module) applyReconstruction(bookID string, deltas []*state.RuntimeStateDelta) (int, error) {
	store, err := m.stateStore(bookID)
	if err != nil {
		return 0, err
	}

	current, err := store.Load()
	if err != nil {
		return 0, err
	}

	applied := 0

	for _, delta := range deltas {
		// A snapshot before each chapter, so a reconstruction can be rolled back
		// exactly like a written chapter.
		if err := store.SaveSnapshot(current.Manifest.LastAppliedChapter+1, current); err != nil {
			return applied, err
		}

		next, applyErr := state.ApplyDelta(current, *delta, false)
		if applyErr != nil {
			return applied, applyErr
		}

		if err := store.Save(next); err != nil {
			return applied, err
		}

		current = next
		applied++
	}

	return applied, nil
}

// writeReconstructionReport writes a book's reconstruction report.
func (m *Module) writeReconstructionReport(bookID string, report *reconstruct.Report, conflicts []reconstruct.Conflict) error {
	path, err := m.reconstructionReportPath(bookID)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	payload := map[string]any{
		"report":    report,
		"conflicts": conflicts,
	}

	content, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(path, content, 0o644)
}
