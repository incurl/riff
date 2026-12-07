package inkos

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/translation"
	"github.com/incurl/riff/pb/jobs"
)

// translationsDir is where a book's translation projects live, relative to the
// book's folder.
//
// It is inside the book's OWN folder, so a translation travels with the book: an
// author who git-inits a workspace gets the translation in the same commit, and a
// workspace moved to another machine keeps it.
const translationsDir = "translations"

// translationStore returns the store for a book's translation projects.
func (m *Module) translationStore(bookID string) (translation.Store, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return nil, err
	}

	return translation.NewFileStore(filepath.Join(directory, translationsDir)), nil
}

// createTranslationHandler creates a translation project for a book.
//
// # THE SOURCE IS THE BOOK'S OWN PROSE
//
// A translation project is built from the book's chapters, so the thing being
// translated is the thing the pipeline wrote. A separate source would be a second
// copy of the text, and the two would drift.
func (m *Module) createTranslationHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	var request struct {
		TargetLanguage  string `json:"target_language"`
		Title           string `json:"title"`
		SegmentMaxChars int    `json:"segment_max_chars"`
	}

	if err := decodeBody(e.Request, &request); err != nil {
		return e.BadRequestError("the translation body is not valid JSON", err)
	}

	target := strings.TrimSpace(request.TargetLanguage)
	if target == "" {
		return e.BadRequestError("a translation needs a target language", nil)
	}

	source, err := m.readBookProse(record.Id)
	if err != nil {
		return e.InternalServerError("could not read the book's chapters", err)
	}

	if source == "" {
		return e.BadRequestError("the book has no chapters to translate", nil)
	}

	store, err := m.translationStore(record.Id)
	if err != nil {
		return e.InternalServerError("could not resolve the book's translation folder", err)
	}

	projectID := record.Id

	manifest, err := translation.CreateProject(e.Request.Context(), store, translation.CreateProjectInput{
		ID:              projectID,
		Title:           request.Title,
		SourceLanguage:  record.GetString("language"),
		TargetLanguage:  target,
		SourceText:      source,
		SourceKind:      "text",
		SegmentMaxChars: request.SegmentMaxChars,
	})
	if err != nil {
		return e.BadRequestError("could not create the translation project: "+err.Error(), err)
	}

	return e.JSON(http.StatusCreated, translationManifestPayload(manifest))
}

// listTranslationsHandler lists a book's translation projects.
//
// A book has one translation project today — the one named after the book — so
// this answers the project's state rather than a list. It is shaped as a list
// because a book may carry more than one later, and a shape that changes is a
// shape a client has to be taught twice.
func (m *Module) listTranslationsHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	store, err := m.translationStore(record.Id)
	if err != nil {
		return e.InternalServerError("could not resolve the book's translation folder", err)
	}

	manifest, err := store.LoadManifest(e.Request.Context(), record.Id)
	if err != nil {
		// No project yet is not an error: it is a book that has not been translated.
		return e.JSON(http.StatusOK, map[string]any{"translations": []any{}})
	}

	return e.JSON(http.StatusOK, map[string]any{
		"translations": []any{translationManifestPayload(manifest)},
	})
}

// readBookProse reads a book's chapters as one text.
//
// The chapters are concatenated with their headings, so the translation's own
// chapter splitting finds the same structure the writer wrote.
func (m *Module) readBookProse(bookID string) (string, error) {
	chapters, err := m.readChapters(bookID)
	if err != nil {
		return "", err
	}

	parts := make([]string, 0, len(chapters))
	for _, chapter := range chapters {
		title := chapter.Title
		if title == "" {
			title = "Chapter " + itoa(chapter.Number)
		}

		parts = append(parts, "# "+title+"\n\n"+chapter.Body)
	}

	return strings.Join(parts, "\n\n"), nil
}

// itoa renders an int without pulling in strconv for one call.
func itoa(value int) string {
	if value == 0 {
		return "0"
	}

	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}

	return digits
}

// translationManifestPayload renders a manifest for the wire.
func translationManifestPayload(manifest translation.Manifest) map[string]any {
	chapters := make([]map[string]any, 0, len(manifest.Chapters))
	for _, chapter := range manifest.Chapters {
		chapters = append(chapters, map[string]any{
			"number":              chapter.Number,
			"title":               chapter.Title,
			"segment_count":       chapter.SegmentCount,
			"char_count":          chapter.CharCount,
			"translated_segments": chapter.TranslatedSegments,
			"translated":          chapter.Translated(),
			"review_summary":      chapter.ReviewSummary,
		})
	}

	return map[string]any{
		"id":              manifest.ID,
		"title":           manifest.Title,
		"source_language": manifest.SourceLanguage,
		"target_language": manifest.TargetLanguage,
		"source_kind":     manifest.SourceKind,
		"created_at":      manifest.CreatedAt,
		"updated_at":      manifest.UpdatedAt,
		"chapters":        chapters,
	}
}

// runTranslationHandler translates a book's project.
//
// # IT IS ENQUEUED, NOT RUN INLINE
//
// A translation is minutes of model calls per chapter, so it goes on the instance's
// Backlite queue — the same queue the chapter writes use, and for the same
// reason: holding a request open for a book-long job is how a small machine stops
// answering.
//
// The chapter task carries the book id; the translation is a project named after
// the book, so the worker resumes whatever is pending.
func (m *Module) runTranslationHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	if !m.HasModel() {
		return unavailable(e, "no model is configured, so nothing can be translated")
	}

	if jobs.FromApp(m.app) == nil {
		return unavailable(e, "the background queue is not running")
	}

	store, err := m.translationStore(record.Id)
	if err != nil {
		return e.InternalServerError("could not resolve the book's translation folder", err)
	}

	if _, err := store.LoadManifest(e.Request.Context(), record.Id); err != nil {
		return e.BadRequestError("the book has no translation project", err)
	}

	// The enqueue itself.
	if err := m.enqueueTranslation(record.Id); err != nil {
		return e.InternalServerError("could not enqueue the translation", err)
	}

	return e.JSON(http.StatusAccepted, map[string]any{
		"status":  "queued",
		"book_id": record.Id,
	})
}
