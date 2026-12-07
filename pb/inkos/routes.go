package inkos

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/skill"
	"github.com/incurl/riff/pb/inkos/core/state"
	"github.com/incurl/riff/pb/jobs"
)

// errInvalidBookID is returned for an id that could not name a folder.
var errInvalidBookID = errors.New("inkos: invalid book id")

// The request bodies this surface accepts.
//
// They are the shapes an MCP tool or a future CLI sends too: the routing layer
// only parses, and every decision is made by the core.
type createBookRequest struct {
	Title            string `json:"title"`
	Slug             string `json:"slug"`
	Language         string `json:"language"`
	TargetChapters   int    `json:"target_chapters"`
	ChapterWordCount int    `json:"chapter_word_count"`
}

// applyDeltaRequest carries the patch a pipeline stage proposes.
type applyDeltaRequest struct {
	Delta        state.RuntimeStateDelta `json:"delta"`
	AllowReapply bool                    `json:"allow_reapply"`
	// Snapshot instructs the adapter to take the pre-apply snapshot, which is the
	// rollback point. It defaults to true because a delta without a rollback point
	// is an irreversible edit.
	Snapshot *bool `json:"snapshot"`
}

// mount registers every `/ink/*` route.
//
// Every path is a METHODED pattern: a method-less registration would collide with
// the SPA catch-all and panic `http.ServeMux` at startup, which is the trap the
// reader's module documents.
func (m *Module) mount(e *core.ServeEvent) error {
	prefix := m.opts.Prefix
	api := prefix + "/api"

	e.Router.GET(prefix+"/health", m.healthHandler)

	e.Router.GET(api+"/books", m.listBooksHandler)
	e.Router.POST(api+"/books", m.createBookHandler)

	e.Router.GET(api+"/books/{bookID}", m.getBookHandler)
	e.Router.GET(api+"/books/{bookID}/state", m.getStateHandler)
	e.Router.GET(api+"/books/{bookID}/projections", m.getProjectionsHandler)
	e.Router.POST(api+"/books/{bookID}/delta", m.applyDeltaHandler)
	e.Router.POST(api+"/books/{bookID}/rollback/{chapter}", m.rollbackHandler)
	e.Router.POST(api+"/books/{bookID}/chapters/{chapter}/write", m.writeChapterHandler)
	e.Router.POST(api+"/books/{bookID}/import", m.importBookHandler)
	e.Router.GET(api+"/books/{bookID}/events", m.eventsHandler)
	e.Router.GET(api+"/books/{bookID}/export.epub", m.exportBookHandler)

	// The translation surface. A translation is a project hanging off a book, and
	// it runs on the queue like every other model-bound job.
	e.Router.GET(api+"/books/{bookID}/translations", m.listTranslationsHandler)
	e.Router.POST(api+"/books/{bookID}/translations", m.createTranslationHandler)
	e.Router.POST(api+"/books/{bookID}/translations/run", m.runTranslationHandler)

	// The reconstruction surface. It turns an existing manuscript into a book
	// WITH STATE, which is the hard half of an import.
	e.Router.POST(api+"/books/{bookID}/reconstruct", m.reconstructManuscriptHandler)
	e.Router.GET(api+"/books/{bookID}/reconstruction", m.reconstructReportHandler)

	// The style surface. A reference text is analysed into a style fingerprint:
	// transferable craft, anchored to quotes, and carrying none of the source's
	// names, wording or scene order.
	e.Router.GET(api+"/books/{bookID}/styles", m.listStyleReferencesHandler)
	e.Router.POST(api+"/books/{bookID}/styles", m.createStyleReferenceHandler)

	e.Router.GET(api+"/skills", m.skillsHandler)
	e.Router.GET(api+"/skills/{skillID}", m.skillHandler)

	// The operator surface. Both are administrator-only: the payload carries the
	// provider credentials, and a caller who may not read a key must not be able to
	// learn whether one is configured either.
	e.Router.GET(api+"/settings", m.getSettingsHandler)
	e.Router.PUT(api+"/settings", m.updateSettingsHandler)

	// The Studio-compatible surface. It serves the vendored SPA's own wire format
	// so the front end needs no fork; see studio_api.go for why that matters more
	// than reusing this module's own shapes.
	if err := m.mountStudioAPI(e); err != nil {
		return err
	}

	// The explicit refusals, which must be registered even though they refuse:
	// an unrouted path under /ink/api/v1 answers 200 with the Memos SPA's shell,
	// and a client that parses that markup as data reports a rendering fault rather
	// than a missing capability.
	if err := m.mountStudioRefusals(e); err != nil {
		return err
	}

	if err := m.mountStudioSPA(e); err != nil {
		return err
	}

	return nil
}

// healthHandler reports the mount and the books root.
//
// It is PUBLIC on purpose: it is a liveness probe for the mount, and it discloses
// nothing but the two facts an operator already knows.
func (m *Module) healthHandler(e *core.RequestEvent) error {
	return e.JSON(http.StatusOK, map[string]any{
		"status":  "ok",
		"module":  "inkos",
		"version": m.opts.Version,
		"prefix":  m.opts.Prefix,
	})
}

// listBooksHandler lists the caller's books.
func (m *Module) listBooksHandler(e *core.RequestEvent) error {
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

	books := make([]map[string]any, 0, len(records))
	for _, record := range records {
		books = append(books, bookSummary(record))
	}

	return e.JSON(http.StatusOK, map[string]any{"items": books, "total": len(books)})
}

// createBookHandler registers a book and initialises its folder.
//
// # Two writes, one outcome
//
// The registry row must not exist without its folder, or a book would appear in
// the list and 500 when opened. So: create the row, initialise the state, and
// DELETE the row if the initialisation fails. The folder is created by the same
// atomic set that writes the state, so a partial folder cannot survive either.
func (m *Module) createBookHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	var request createBookRequest
	if err := decodeBody(e.Request, &request); err != nil {
		return e.BadRequestError("invalid request body", err)
	}

	title := strings.TrimSpace(request.Title)
	if title == "" {
		return e.BadRequestError("a title is required", nil)
	}
	slug := slugify(request.Slug)
	if slug == "" {
		slug = slugify(title)
	}
	if slug == "" {
		return e.BadRequestError("a slug is required", nil)
	}

	language := state.Language(strings.TrimSpace(request.Language))
	if language == "" {
		language = state.LanguageZH
	}
	if !language.Valid() {
		return e.BadRequestError("language must be zh or en", nil)
	}

	collection, err := m.app.FindCachedCollectionByNameOrId(collectionBooks)
	if err != nil {
		return e.InternalServerError("the inkos_books collection is missing", err)
	}

	record := core.NewRecord(collection)
	record.Set("owner", owner.Id)
	record.Set("title", title)
	record.Set("slug", slug)
	record.Set("language", string(language))
	record.Set("status", "active")
	record.Set("target_chapters", request.TargetChapters)
	record.Set("chapter_word_count", request.ChapterWordCount)

	if err := m.app.Save(record); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return e.BadRequestError("a book with that slug already exists", nil)
		}
		return e.InternalServerError("could not create the book", err)
	}

	store, storeErr := m.stateStore(record.Id)
	if storeErr != nil {
		m.discardBook(record)
		return e.InternalServerError("could not resolve the book folder", storeErr)
	}

	if _, err := store.CreateInitial(language, nil); err != nil {
		// The row is meaningless without the folder it points at.
		m.discardBook(record)
		return e.InternalServerError("could not initialise the book state", err)
	}

	return e.JSON(http.StatusCreated, bookSummary(record))
}

// getBookHandler returns one book's registry row plus its state summary.
//
// The summary is read from the FILES, not from the row: the row does not know the
// chapter count, because the truth is on disk.
func (m *Module) getBookHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	response := bookSummary(record)

	store, storeErr := m.stateStore(record.Id)
	if storeErr != nil {
		return e.InternalServerError("could not resolve the book folder", storeErr)
	}

	snapshot, err := store.Load()
	if err != nil {
		// The row exists but the folder does not read: report it rather than
		// pretending the book is empty, because re-initialising would discard the
		// author's truth.
		response["state_error"] = err.Error()
		return e.JSON(http.StatusOK, response)
	}

	response["last_applied_chapter"] = snapshot.Manifest.LastAppliedChapter
	response["current_chapter"] = snapshot.CurrentState.Chapter
	response["hook_count"] = len(snapshot.Hooks.Hooks)
	response["summary_count"] = len(snapshot.ChapterSummaries.Rows)
	response["language"] = string(snapshot.Manifest.Language)

	return e.JSON(http.StatusOK, response)
}

// getStateHandler returns the authoritative snapshot as JSON.
//
// It is a READ of the truth files: an agent may fetch this to decide what to write
// next, and it may not write it back — the only write path is /delta.
func (m *Module) getStateHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	store, storeErr := m.stateStore(record.Id)
	if storeErr != nil {
		return e.InternalServerError("could not resolve the book folder", storeErr)
	}

	snapshot, err := store.Load()
	if err != nil {
		return e.InternalServerError("could not read the book state", err)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"manifest":          snapshot.Manifest,
		"current_state":     snapshot.CurrentState,
		"hooks":             snapshot.Hooks,
		"chapter_summaries": snapshot.ChapterSummaries,
	})
}

// getProjectionsHandler returns the three derived Markdown views.
//
// They are RENDERED on demand from the truth files rather than read from disk, so
// a hand-edited projection can never be served as if it were current.
func (m *Module) getProjectionsHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	store, storeErr := m.stateStore(record.Id)
	if storeErr != nil {
		return e.InternalServerError("could not resolve the book folder", storeErr)
	}

	snapshot, err := store.Load()
	if err != nil {
		return e.InternalServerError("could not read the book state", err)
	}

	currentState, hooks, summaries := state.Projections(snapshot)

	return e.JSON(http.StatusOK, map[string]any{
		"current_state":     currentState,
		"pending_hooks":     hooks,
		"chapter_summaries": summaries,
	})
}

// applyDeltaHandler applies a state PATCH and returns the new summary.
//
// # The patch-only rule, enforced at the edge
//
// There is no endpoint that accepts a whole snapshot. A caller may only propose
// upserts, expires, resolves and defers, which the core validates and folds in.
// That is what stops an LLM from rewriting the world: the worst a bad patch can do
// is add facts and hooks, which the reducer then refuses or the audit catches.
func (m *Module) applyDeltaHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	var request applyDeltaRequest
	if err := decodeBody(e.Request, &request); err != nil {
		return e.BadRequestError("invalid request body", err)
	}

	store, storeErr := m.stateStore(record.Id)
	if storeErr != nil {
		return e.InternalServerError("could not resolve the book folder", storeErr)
	}

	current, err := store.Load()
	if err != nil {
		return e.InternalServerError("could not read the book state", err)
	}

	// A rollback point by default: a delta that cannot be undone is an
	// irreversible edit to the author's book, and the pipeline takes one per
	// chapter upstream.
	takeSnapshot := request.Snapshot == nil || *request.Snapshot
	if takeSnapshot {
		if err := store.SaveSnapshot(current.Manifest.LastAppliedChapter+1, current); err != nil {
			return e.InternalServerError("could not take the snapshot", err)
		}
	}

	next, applyErr := state.ApplyDelta(current, request.Delta, request.AllowReapply)
	if applyErr != nil {
		var deltaErr *state.DeltaError
		if errors.As(applyErr, &deltaErr) {
			return e.JSON(http.StatusConflict, map[string]any{
				"code":                  deltaErr.Code,
				"message":               deltaErr.Message,
				"last_applied_chapter":  deltaErr.LastAppliedChapter,
				"requested_chapter":     deltaErr.RequestedChapter,
				"first_pending_chapter": deltaErr.FirstPendingChapter,
			})
		}
		return e.BadRequestError(applyErr.Error(), nil)
	}

	if err := store.Save(next); err != nil {
		return e.InternalServerError("could not save the book state", err)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"last_applied_chapter": next.Manifest.LastAppliedChapter,
		"fact_count":           len(next.CurrentState.Facts),
		"hook_count":           len(next.Hooks.Hooks),
		"summary_count":        len(next.ChapterSummaries.Rows),
	})
}

// rollbackHandler restores the state as it stood before a chapter.
func (m *Module) rollbackHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	chapter, convErr := strconv.Atoi(pathParam(e, "chapter"))
	if convErr != nil || chapter < 0 {
		return e.BadRequestError("the chapter must be a non-negative integer", nil)
	}

	store, storeErr := m.stateStore(record.Id)
	if storeErr != nil {
		return e.InternalServerError("could not resolve the book folder", storeErr)
	}

	snapshot, err := store.LoadAtChapter(chapter)
	if err != nil {
		return e.NotFoundError("there is no snapshot for that chapter", err)
	}

	if err := store.Save(snapshot); err != nil {
		return e.InternalServerError("could not restore the snapshot", err)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"restored_chapter": snapshot.Manifest.LastAppliedChapter,
	})
}

// writeChapterHandler ENQUEUES a chapter write.
//
// # It enqueues; it does not run the pipeline
//
// A chapter is minutes of model calls. Running it inline would hold the request
// open, and on a small machine it would make every concurrent chapter a second copy
// of the pipeline in memory. The task goes on the instance's Backlite queue, which
// already provides durability, a concurrency cap, retry bookkeeping and the operator
// dashboard — so this module gets all four without a queue of its own.
//
// The answer is 202 Accepted, not 200: the chapter does not exist yet. The caller
// polls the book (`last_applied_chapter`) or the dashboard.
func (m *Module) writeChapterHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	chapter, conversionErr := strconv.Atoi(pathParam(e, "chapter"))
	if conversionErr != nil || chapter < 1 {
		return e.BadRequestError("the chapter must be a positive integer", nil)
	}

	// Refuse at the door rather than queue a task that cannot succeed. A queued
	// failure would fill the dashboard's failure list with work nobody could have
	// completed, and the caller would have been told 202.
	if !m.HasModel() {
		return unavailable(e, "no model is configured, so no chapter can be written")
	}
	if jobs.FromApp(m.app) == nil {
		return unavailable(e, "the background queue is not running")
	}

	var request struct {
		Brief       string `json:"brief"`
		TargetWords int    `json:"target_words"`
		Style       string `json:"style"`
	}
	if decodeErr := decodeBody(e.Request, &request); decodeErr != nil {
		// An empty body is allowed: a brief is optional.
		request = struct {
			Brief       string `json:"brief"`
			TargetWords int    `json:"target_words"`
			Style       string `json:"style"`
		}{}
	}

	// A named style is refused HERE rather than queued, for the same reason the
	// model check is: a task that drafts without the guide its author chose would
	// fill the dashboard with books that look written and are not what was asked
	// for. An author who names nothing gets no guide, which is the ordinary case.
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
		"book_id": record.Id,
		"chapter": chapter,
		"status":  "queued",
		"queue":   jobs.QueueInkOSChapter,
	})
}

// unavailable answers 503 with a message.
//
// PocketBase's RequestEvent has no ServiceUnavailableError helper, and a 500 would
// be wrong: nothing failed, the instance is not configured to do this yet.
func unavailable(e *core.RequestEvent, message string) error {
	return e.JSON(http.StatusServiceUnavailable, map[string]any{
		"status":  http.StatusServiceUnavailable,
		"message": message,
	})
}

// skillsHandler serves the module's skill catalogue.
//
// # It is the resolution, not just a list
//
// A caller may pass `requested` and `disabled` (comma-separated) and gets upstream's
// five answers back: what would be used, what was forced, what was requested and does
// not exist, what the operator disabled, and what is available. A plain list would
// make "I asked for a skill and got nothing" indistinguishable from "that skill does
// not exist", which is the one thing a caller must be able to tell apart.
//
// The BODY of each skill is not served here: a menu does not need to download every
// method. It is served on the single-skill endpoint.
func (m *Module) skillsHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}
	_ = owner

	query := e.Request.URL.Query()
	resolution := m.skills.Resolve(
		splitList(query.Get("requested")),
		splitList(query.Get("disabled")),
	)

	used := make([]map[string]any, 0, len(resolution.UsedSkills))
	for _, item := range resolution.UsedSkills {
		used = append(used, skill.Summary(item))
	}

	available := make([]map[string]any, 0, len(resolution.AvailableSkills))
	for _, item := range resolution.AvailableSkills {
		available = append(available, skill.Summary(item))
	}

	return e.JSON(http.StatusOK, map[string]any{
		"used":          used,
		"forced":        resolution.ForcedSkillIDs,
		"missing":       resolution.MissingSkillIDs,
		"disabled":      resolution.DisabledSkillIDs,
		"available":     available,
		"available_ids": resolution.AvailableSkillIDs,
	})
}

// skillHandler serves one skill, including its body.
func (m *Module) skillHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}
	_ = owner

	item, found := m.skills.Get(pathParam(e, "skillID"))
	if !found {
		// A miss is a 404, not an empty object: the caller asked for a method by name
		// and there is no such method.
		return e.NotFoundError("this skill does not exist", nil)
	}

	return e.JSON(http.StatusOK, map[string]any{
		"id":          item.ID,
		"name":        item.Name,
		"description": item.Description,
		"source":      string(item.Source),
		"body":        item.Body,
	})
}

// splitList parses a comma-separated query value.
func splitList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}

	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}

	return out
}
