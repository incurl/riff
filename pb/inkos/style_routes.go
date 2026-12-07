package inkos

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/style"
)

// styleDir is where a book's style references live, relative to the book's
// folder.
//
// It is inside the book's OWN folder, so a reference travels with the book: an
// author who git-inits a workspace gets the reference and its fingerprint in
// the same commit.
const styleDir = "styles"

// styleReference is one reference text on disk.
//
// The file name is the reference's id, and the extension is `.md` — so a
// reference is ordinary Markdown, readable without this module.
type styleReference struct {
	// ID is the reference's id: the file name without its extension.
	ID string `json:"id"`
	// Title is the reference's first heading, or its id.
	Title string `json:"title"`
	// Fingerprint is the analysed style, when it has been analysed.
	Fingerprint *style.Fingerprint `json:"fingerprint,omitempty"`
}

// styleReferencePath is where a book's reference lives.
func (m *Module) styleReferencePath(bookID, referenceID string) (string, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return "", err
	}

	// The id names a file, so it must BE a name: a path with a separator in it
	// would read outside the book's own folder.
	if err := validateStyleReferenceID(referenceID); err != nil {
		return "", err
	}

	return filepath.Join(directory, styleDir, referenceID+".md"), nil
}

// validateStyleReferenceID refuses an id that is not a plain file name.
//
// # Why both path builders share it
//
// A reference's text and its fingerprint are TWO files named from the SAME
// caller-supplied id, and a guard on only one of them is a guard on neither:
// the fingerprint path is read by the chapter worker, which never sees the
// create route's validation. So the rule lives here, and both builders call it.
func validateStyleReferenceID(referenceID string) error {
	if referenceID != filepath.Base(referenceID) ||
		strings.ContainsAny(referenceID, `/\`) ||
		referenceID == "." || referenceID == ".." {
		return pkgerrors.New("inkos: the style reference id is not a name")
	}

	return nil
}

// listStyleReferencesHandler lists a book's style references.
//
// A book with no references is a book with an empty list, and that is not an
// error — it is a state.
func (m *Module) listStyleReferencesHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	references, readErr := m.readStyleReferences(record.Id)
	if readErr != nil {
		return e.InternalServerError("could not read the style references", readErr)
	}

	return e.JSON(http.StatusOK, map[string]any{"references": references})
}

// createStyleReferenceHandler stores a reference text and analyses it.
//
// # IT IS ANALYSED IMMEDIATELY
//
// A reference that has not been analysed is a reference that cannot be used, and
// the analysis is the cheap half — one model call against a passage the author
// already has. So the reference is stored and analysed in one request, and the
// fingerprint comes back with it.
//
// The fingerprint is written NEXT TO the reference, so the author can read it,
// edit it, and see what the analysis found without opening the module.
func (m *Module) createStyleReferenceHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	var request struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}

	if err := decodeBody(e.Request, &request); err != nil {
		return e.BadRequestError("the style reference body is not valid JSON", err)
	}

	referenceID := strings.TrimSpace(request.ID)
	if referenceID == "" {
		return e.BadRequestError("a style reference needs an id", nil)
	}

	if strings.TrimSpace(request.Text) == "" {
		return e.BadRequestError("a style reference needs text", nil)
	}

	path, err := m.styleReferencePath(record.Id, referenceID)
	if err != nil {
		return e.BadRequestError("the style reference id is not a name", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return e.InternalServerError("could not create the style folder", err)
	}

	if err := os.WriteFile(path, []byte(request.Text), 0o644); err != nil {
		return e.InternalServerError("could not write the style reference", err)
	}

	// The analysis. A reference with no model cannot be analysed, and saying so
	// is better than storing a reference that silently has no fingerprint.
	fingerprint, analysed, err := m.analyseStyleReference(record.Id, referenceID, request.Text)
	if err != nil {
		return err
	}

	return e.JSON(http.StatusCreated, map[string]any{
		"id":          referenceID,
		"title":       styleTitleOf(request.Text, referenceID),
		"analysed":    analysed,
		"fingerprint": fingerprint,
	})
}

// analyseStyleReference analyses a stored reference.
//
// It reports whether the analysis RAN, because a reference stored without a
// model is a reference with no fingerprint — and the caller has to know which
// one they got.
func (m *Module) analyseStyleReference(bookID, referenceID, text string) (*style.Fingerprint, bool, error) {
	if !m.HasModel() {
		return nil, false, nil
	}

	router := m.currentRouter()
	if router == nil {
		return nil, false, nil
	}

	client, err := router.Client("default")
	if err != nil {
		return nil, false, pkgerrors.Wrap(err, "inkos: could not resolve a model")
	}

	fingerprint, err := style.Analyse(context.Background(), style.NewLLMModel(client, 0), text)
	if err != nil {
		return nil, false, pkgerrors.Wrap(err, "inkos: the style analysis failed")
	}

	if err := m.writeStyleFingerprint(bookID, referenceID, &fingerprint); err != nil {
		return nil, false, pkgerrors.Wrap(err, "inkos: could not write the style fingerprint")
	}

	return &fingerprint, true, nil
}

// styleFingerprintPath is where a reference's fingerprint lives.
func (m *Module) styleFingerprintPath(bookID, referenceID string) (string, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return "", err
	}

	// Same rule as the reference's own path: this one is READ by the chapter
	// worker from a queued id, so it cannot rely on the create route's validation.
	if err := validateStyleReferenceID(referenceID); err != nil {
		return "", err
	}

	return filepath.Join(directory, styleDir, referenceID+".style.json"), nil
}

// writeStyleFingerprint writes a reference's fingerprint.
func (m *Module) writeStyleFingerprint(bookID, referenceID string, fingerprint *style.Fingerprint) error {
	path, err := m.styleFingerprintPath(bookID, referenceID)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	content, err := json.MarshalIndent(fingerprint, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(path, content, 0o644)
}

// readStyleReferences reads a book's style references.
//
// A folder that does not exist is an empty list: a book with no references has
// no references, and that is not a failure.
func (m *Module) readStyleReferences(bookID string) ([]styleReference, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return nil, err
	}

	folder := filepath.Join(directory, styleDir)

	entries, err := os.ReadDir(folder)
	if err != nil {
		if os.IsNotExist(err) {
			return []styleReference{}, nil
		}

		return nil, err
	}

	references := make([]styleReference, 0, len(entries))

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}

		id := strings.TrimSuffix(entry.Name(), ".md")

		content, readErr := os.ReadFile(filepath.Join(folder, entry.Name()))
		if readErr != nil {
			return nil, readErr
		}

		reference := styleReference{
			ID:    id,
			Title: styleTitleOf(string(content), id),
		}

		// The fingerprint, when it has been analysed.
		fingerprintPath := filepath.Join(folder, id+".style.json")
		if fingerprintContent, fingerprintErr := os.ReadFile(fingerprintPath); fingerprintErr == nil {
			var fingerprint style.Fingerprint
			if json.Unmarshal(fingerprintContent, &fingerprint) == nil {
				reference.Fingerprint = &fingerprint
			}
		}

		references = append(references, reference)
	}

	return references, nil
}

// styleGuideFor renders a style reference's analysis as an operational guide.
//
// # Why it returns "" instead of an error for a missing analysis
//
// An author can create a reference and write a chapter before (or without) the
// analysis running — and an absent analysis is a book written without a
// reference, not a failure. Returning an error would refuse a chapter the caller
// is entitled to write. A reference that exists but has no fingerprint is the
// same case one step further along.
//
// A reference ID that names nothing IS an error the caller must see, but the
// caller supplies it, so the route validates it before the task is queued; by
// the time the worker runs, the only honest answer is "no guide".
func (m *Module) styleGuideFor(bookID, referenceID string) string {
	if strings.TrimSpace(referenceID) == "" {
		return ""
	}

	path, err := m.styleFingerprintPath(bookID, referenceID)
	if err != nil {
		return ""
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	var fingerprint style.Fingerprint
	if err := json.Unmarshal(content, &fingerprint); err != nil {
		// A corrupt fingerprint is not a reason to refuse the chapter: the guide is
		// an improvement to the prose, not a precondition for it.
		return ""
	}

	return fingerprint.Format()
}

// styleReferenceExists reports whether a book has a reference with this ID.
//
// The route uses it to refuse a task that names a reference the book does not
// have BEFORE the task is queued — because a queued chapter that silently drafts
// without the guide its author chose is worse than a refusal that says so.
func (m *Module) styleReferenceExists(bookID, referenceID string) bool {
	path, err := m.styleReferencePath(bookID, referenceID)
	if err != nil {
		return false
	}

	info, statErr := os.Stat(path)

	return statErr == nil && !info.IsDir()
}

// styleTitleOf reads a reference's title from its first heading.
//
// A reference with no heading has no title, and the id is the fallback — a
// reference with no title is still a reference.
func styleTitleOf(text, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		if !strings.HasPrefix(trimmed, "#") {
			return fallback
		}

		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}

		if level > 3 || level >= len(trimmed) || trimmed[level] != ' ' {
			return fallback
		}

		title := strings.TrimSpace(trimmed[level+1:])
		if title == "" {
			return fallback
		}

		return title
	}

	return fallback
}
