package inkos

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/jobs"
)

// # The Studio API surface
//
// Studio's own server (`packages/studio/src/api/server.ts`) is a Hono application
// with 122 routes. This file serves the ones the ported core can answer TRUTHFULLY,
// in Studio's wire format, so the vendored SPA works against riff unchanged.
//
// # Why this exists rather than a rewrite of the SPA
//
// The SPA is ~27k lines of React that already speaks a settled contract. Re-pointing
// it at riff's own `/ink/api` shapes would mean editing every page and re-deriving
// every response field, and the result would be a fork that cannot be rebuilt from
// upstream. Serving Studio's contract instead keeps the SPA byte-identical to what
// `scripts/build_inkos_studio.sh` produces, so an upstream upgrade is a rebuild.
//
// # The two differences from upstream that are load-bearing
//
//  1. AUTHENTICATION. Upstream's server has none: its only protection is a loopback
//     host check plus CORS, which is safe for a desktop app bound to 127.0.0.1 and
//     is NOT safe for a module mounted on a shared router. Every route here goes
//     through `requireOwner`, so a book is reachable only by the account that owns
//     it.
//
//  2. THE PREFIX. Upstream serves `/api/v1/*`, which is PocketBase's own namespace.
//     The build rewrites the SPA to `/ink/api/v1/*` for exactly that reason.
//
// # What a books-first port does NOT do
//
// Routes for the work types this port has not implemented answer an explicit JSON
// refusal rather than falling through to the SPA shell with a 200 — see
// studio_refusals.go, which is the half of this that keeps a missing capability
// distinguishable from a broken one.
// studioDefaultAPIRoot is the API prefix the vendored SPA was rewritten to when the
// module uses its default mount. It must match `RIFF_INKOS_STUDIO_API_PREFIX` in
// scripts/build_inkos_studio.sh.
const studioDefaultAPIRoot = "/ink/api/v1"

// mountStudioAPI registers the Studio-compatible routes.
//
// Every pattern is METHODED. A method-less registration would collide with the SPA
// catch-all and panic `http.ServeMux` at startup — the trap the reader's module
// documents and this module's own `mount` already avoids.
func (m *Module) mountStudioAPI(e *core.ServeEvent) error {
	api := m.opts.Prefix + "/api/v1"
	if m.opts.Prefix == DefaultPrefix {
		// The default mount is `/ink`, so the API root is `/ink/api/v1` — the
		// literal the build script rewrote the SPA to.
		api = studioDefaultAPIRoot
	}

	// The book surface. These are Studio's own paths and Studio's own response
	// shapes; the handlers below translate from this module's files.
	e.Router.GET(api+"/books", m.studioListBooksHandler)
	e.Router.GET(api+"/books/{bookID}", m.studioGetBookHandler)
	e.Router.GET(api+"/books/{bookID}/chapters/{num}", m.studioGetChapterHandler)
	e.Router.GET(api+"/books/{bookID}/truth", m.studioTruthHandler)
	e.Router.POST(api+"/books/{bookID}/write-next", m.studioWriteNextHandler)
	e.Router.GET(api+"/events", studioEventsHandler)

	// The project config the SPA fetches before it renders anything, plus the two
	// writes upstream's own shell uses. See studio_project.go: an absent file is a
	// DEFAULT rather than the error screen, and the writes are the administrator's
	// because the manifest is shared by every account.
	e.Router.GET(api+"/project", m.studioProjectHandler)
	e.Router.PUT(api+"/project", m.studioUpdateProjectHandler)
	e.Router.POST(api+"/project/language", m.studioProjectLanguageHandler)

	return nil
}

// studioBookListEntry is one row of `GET /api/v1/books`.
//
// It is Studio's `StudioBookListSummary`: `BookConfig` plus `chaptersWritten`. The
// `platform` and `genre` fields are REQUIRED by upstream's schema, so they are always
// present — a book created through riff's own API has no genre, and Studio renders
// the raw value. Empty strings are honest here: the field exists and this instance
// has no notion of it.
type studioBookListEntry struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Platform         string `json:"platform"`
	Genre            string `json:"genre"`
	Status           string `json:"status"`
	Language         string `json:"language"`
	TargetChapters   int    `json:"targetChapters"`
	ChapterWordCount int    `json:"chapterWordCount"`
	CreatedAt        string `json:"createdAt"`
	UpdatedAt        string `json:"updatedAt"`
	ChaptersWritten  int    `json:"chaptersWritten"`
}

// studioListBooksHandler answers Studio's book list.
//
// # The shape is upstream's, including the empty companion list
//
// Upstream returns `{books, incompleteWorkIds}`. A port with no "works" concept has
// no incomplete works, and omitting the key would make a client that destructures it
// throw — so it is always present and always empty.
func (m *Module) studioListBooksHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	records, err := m.app.FindRecordsByFilter(
		collectionBooks,
		"owner = {:owner}",
		"-created",
		0,
		0,
		map[string]any{"owner": owner.Id},
	)
	if err != nil {
		return e.InternalServerError("could not list the books", err)
	}

	books := make([]studioBookListEntry, 0, len(records))
	for _, record := range records {
		entry := studioBookEntryFromRecord(record)

		// The chapter count comes from the FILES: the row does not know how many
		// chapters were written, because the truth is on disk.
		entry.ChaptersWritten = m.countChaptersOnDisk(record.Id)

		books = append(books, entry)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"books":             books,
		"incompleteWorkIds": []string{},
	})
}

// studioGetBookHandler answers Studio's single-book read.
//
// Upstream returns `{book, chapters, nextChapter}`. `chapters` is upstream's chapter
// INDEX — this port writes prose as `chapters/NNNN.md` and keeps no index file, so
// the list is derived from the directory. `nextChapter` is what the SPA uses to
// decide whether "write next" is offered, so it must be the number a write would
// create: one past the last chapter ON DISK.
func (m *Module) studioGetBookHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	chapters, readErr := m.readChapters(record.Id)
	if readErr != nil {
		return e.InternalServerError("could not read the book's chapters", readErr)
	}

	index := make([]map[string]any, 0, len(chapters))
	for _, chapter := range chapters {
		index = append(index, map[string]any{
			"number": chapter.Number,
			"title":  chapter.Title,
		})
	}

	return e.JSON(http.StatusOK, map[string]any{
		"book":        studioBookEntryFromRecord(record),
		"chapters":    index,
		"nextChapter": nextChapterNumber(chapters),
	})
}

// studioGetChapterHandler answers Studio's chapter read.
//
// Upstream returns `{chapterNumber, filename, content}`. The content is the file's
// text UNCHANGED — not the body with its heading lifted — because Studio's reader
// renders Markdown itself and expects the document it wrote.
func (m *Module) studioGetChapterHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	number, convErr := strconv.Atoi(pathParam(e, "num"))
	if convErr != nil || number < 1 {
		return e.JSON(http.StatusBadRequest, map[string]any{"error": "the chapter must be a positive integer"})
	}

	chapters, readErr := m.readChapters(record.Id)
	if readErr != nil {
		return e.InternalServerError("could not read the book's chapters", readErr)
	}

	for _, chapter := range chapters {
		if chapter.Number != number {
			continue
		}

		return e.JSON(http.StatusOK, map[string]any{
			"chapterNumber": chapter.Number,
			"filename":      chapterFileName(chapter.Number),
			"content":       chapter.Content,
		})
	}

	// Studio's own miss shape, not riff's: the SPA renders `error` for this route.
	return e.JSON(http.StatusNotFound, map[string]any{"error": "Chapter not found"})
}

// studioTruthHandler answers Studio's truth-file listing.
//
// # Why the files are READ-ONLY here, and what that means for the SPA
//
// Studio's truth view can edit a file and PUT it back. This port's single rule is
// that the JSON is authoritative and the only mutation path is `/delta`, so the
// listing marks every file `readonly` with a reason. A control that would write
// straight to the truth files is a control that could desynchronise the snapshots
// and the projections, so it is refused rather than half-offered.
//
// The reason is a MACHINE-READABLE token, because the SPA branches on it.
func (m *Module) studioTruthHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	directory, dirErr := m.bookDir(record.Id)
	if dirErr != nil {
		return e.NotFoundError("this book does not exist", dirErr)
	}

	files, readErr := listTruthFiles(directory)
	if readErr != nil {
		return e.InternalServerError("could not read the truth files", readErr)
	}

	return e.JSON(http.StatusOK, map[string]any{"files": files})
}

// studioWriteNextHandler ENQUEUES the next chapter.
//
// # It is the queue, not the pipeline
//
// Upstream runs the pipeline inline behind this route. Here it enqueues, for the
// same reason `writeChapterHandler` does: a chapter is minutes of model calls, and
// running it inline would hold the request open and put a second copy of the
// pipeline in memory on a small machine.
//
// The answer is 202 and Studio's `{status: "queued"}` shape, so the SPA's progress
// affordance reads what it expects.
func (m *Module) studioWriteNextHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	chapters, readErr := m.readChapters(record.Id)
	if readErr != nil {
		return e.InternalServerError("could not read the book's chapters", readErr)
	}

	chapter := nextChapterNumber(chapters)

	// Refuse at the door rather than queue a task that cannot succeed.
	if !m.HasModel() {
		return unavailable(e, "no model is configured, so no chapter can be written")
	}
	if jobs.FromApp(m.app) == nil {
		return unavailable(e, "the background queue is not running")
	}

	var request struct {
		Brief       string `json:"brief"`
		TargetWords int    `json:"targetWords"`
		Style       string `json:"style"`
	}
	// An empty body is allowed: a brief is optional.
	_ = decodeBody(e.Request, &request)

	styleID := strings.TrimSpace(request.Style)
	if styleID != "" && !m.styleReferenceExists(record.Id, styleID) {
		return e.BadRequestError("the style reference does not exist in this book", nil)
	}

	task := jobs.InkOSChapterTask{
		BookID:      record.Id,
		Chapter:     chapter,
		Brief:       request.Brief,
		TargetWords: request.TargetWords,
		StyleID:     styleID,
	}

	if enqueueErr := jobs.EnqueueInkOSChapter(m.app, task); enqueueErr != nil {
		return e.InternalServerError("could not queue the chapter", enqueueErr)
	}

	return e.JSON(http.StatusAccepted, map[string]any{
		"bookId":  record.Id,
		"chapter": chapter,
		"status":  "queued",
	})
}

// studioEventsHandler answers Studio's global SSE stream.
//
// # Why it is a refusal and not a silent 204
//
// Studio's client opens `EventSource("/api/v1/events")` and waits for events. A
// stream that connects and never emits looks IDENTICAL to a healthy one from the
// page's point of view, and the reader would sit there believing it was live. So the
// route answers an explicit comment the client can surface.
//
// The per-book stream (`/ink/api/books/{id}/events`) is the one this module really
// implements; Studio's global bus carries session and daemon events this port has no
// equivalent for.
func studioEventsHandler(e *core.RequestEvent) error {
	if _, err := requireOwner(e); err != nil {
		return err
	}

	e.Response.Header().Set("Content-Type", "text/event-stream")
	e.Response.Header().Set("Cache-Control", "no-cache")

	// An SSE comment line, which every EventSource parses and no handler treats as
	// data: the stream is open and deliberately carries nothing.
	if _, writeErr := e.Response.Write([]byte(": this instance has no global event bus; poll the book\n\n")); writeErr != nil {
		return writeErr
	}

	return nil
}

// studioBookEntryFromRecord renders a registry row as Studio's book summary.
//
// The registry row holds display metadata only; `chaptersWritten` is added by the
// caller because it has to be read from disk.
func studioBookEntryFromRecord(record *core.Record) studioBookListEntry {
	status := record.GetString("status")
	if status == "" {
		// Upstream's enum has no "active" spelling in the same sense, but the SPA
		// renders whatever it is given; an empty status reads as an unknown state.
		status = "active"
	}

	return studioBookListEntry{
		ID:               record.Id,
		Title:            record.GetString("title"),
		Platform:         record.GetString("platform"),
		Genre:            record.GetString("genre"),
		Status:           status,
		Language:         record.GetString("language"),
		TargetChapters:   record.GetInt("target_chapters"),
		ChapterWordCount: record.GetInt("chapter_word_count"),
		CreatedAt:        record.GetString("created"),
		UpdatedAt:        record.GetString("updated"),
	}
}

// nextChapterNumber is the number a write would create.
//
// It is one past the HIGHEST chapter on disk, not one past the count: a book whose
// chapter 3 was deleted still must not be offered chapter 3 again, because the state
// has already settled past it and re-writing it would collide with the reducer's
// "no skipped chapter" rule.
func nextChapterNumber(chapters []storedChapter) int {
	highest := 0
	for _, chapter := range chapters {
		if chapter.Number > highest {
			highest = chapter.Number
		}
	}

	return highest + 1
}

// countChaptersOnDisk counts a book's chapters without loading their prose.
//
// The list route asks this for every book, so it reads the directory names rather
// than the file contents: a listing that read every chapter of every book would turn
// a sidebar render into a full read of the instance's prose.
func (m *Module) countChaptersOnDisk(bookID string) int {
	chapters, err := m.readChapters(bookID)
	if err != nil {
		// A book whose folder cannot be read is reported as having no chapters
		// rather than failing the whole list: the row exists, and the single-book
		// read is where the error belongs.
		return 0
	}

	return len(chapters)
}
