package api

import (
	"net/http"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The entry endpoints — the reader's core loop.

// entriesResponse is upstream's listing envelope.
type entriesResponse struct {
	Total   int           `json:"total"`
	Entries model.Entries `json:"entries"`
}

// entryIDsResponse is upstream's `GET /v1/entries/ids` envelope.
type entryIDsResponse struct {
	EntryIDs []string `json:"entry_ids"`
}

// sharedEntryResponse carries a new share code.
type sharedEntryResponse struct {
	ShareCode string `json:"share_code"`
}

// listEntriesHandler serves `GET /v1/entries`.
//
// The parameter names and the defaults are upstream's, because a client sends
// them: `offset`/`limit` page, `direction` orders, and the four `before`/`after`
// pairs are the cursor spelling its own clients prefer over an offset.
func (s *Server) listEntriesHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	query := s.entryQueryFromRequest(e)
	query.GloballyVisibleOnly = queryBool(e, "globally_visible", false)

	entries, err := s.store.Entries(c.userID(), query)
	if err != nil {
		return s.storeError(e, err)
	}

	total, err := s.store.CountEntries(c.userID(), query)
	if err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusOK, entriesResponse{Total: total, Entries: entries})
	return nil
}

// entryQueryFromRequest builds the listing filter from the query string.
//
// It is shared by every endpoint that lists entries — `/v1/entries`, a feed's
// entries, a category's entries — because upstream's differ only in the scope
// they set, and a second copy of the paging arithmetic is a second place for the
// offset to mean something different.
func (s *Server) entryQueryFromRequest(e *core.RequestEvent) model.EntryQuery {
	limit := queryInt(e, "limit", 100)
	if limit <= 0 {
		limit = 100
	}
	if limit > s.opts.MaxEntriesPerPage {
		limit = s.opts.MaxEntriesPerPage
	}

	query := model.EntryQuery{
		Status:        strings.TrimSpace(e.Request.URL.Query().Get("status")),
		FeedID:        strings.TrimSpace(e.Request.URL.Query().Get("feed_id")),
		CategoryID:    strings.TrimSpace(e.Request.URL.Query().Get("category_id")),
		Search:        strings.TrimSpace(e.Request.URL.Query().Get("search")),
		BeforeEntryID: strings.TrimSpace(e.Request.URL.Query().Get("before_entry_id")),
		AfterEntryID:  strings.TrimSpace(e.Request.URL.Query().Get("after_entry_id")),
		Order:         strings.TrimSpace(e.Request.URL.Query().Get("order")),
		Direction:     strings.TrimSpace(e.Request.URL.Query().Get("direction")),
		Offset:        queryInt(e, "offset", 0),
		Limit:         limit,
	}

	// `starred` is a tri-state: absent means "either", and a client that wants
	// only bookmarks sends `starred=true`. An explicit `false` is a real filter
	// too, which is why the presence is tracked rather than the value.
	if raw := strings.TrimSpace(e.Request.URL.Query().Get("starred")); raw != "" {
		starred := queryBool(e, "starred", false)
		query.Starred = &starred
	}

	if value, ok := queryTime(e, "before"); ok {
		query.BeforePublishedAt = value
	}
	if value, ok := queryTime(e, "after"); ok {
		query.AfterPublishedAt = value
	}
	if value, ok := queryTime(e, "published_before"); ok {
		query.BeforePublishedAt = value
	}
	if value, ok := queryTime(e, "published_after"); ok {
		query.AfterPublishedAt = value
	}
	if value, ok := queryTime(e, "changed_before"); ok {
		query.BeforeChangedAt = value
	}
	if value, ok := queryTime(e, "changed_after"); ok {
		query.AfterChangedAt = value
	}

	return query
}

// entryIDsHandler serves `GET /v1/entries/ids`.
//
// It answers the IDS of a listing and nothing else, which is what a client uses
// to reconcile a local cache without downloading every body.
func (s *Server) entryIDsHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	query := s.entryQueryFromRequest(e)
	query.GloballyVisibleOnly = queryBool(e, "globally_visible", false)
	// The bodies are the expensive part and this endpoint returns none.
	query.WithContent = false

	entries, err := s.store.Entries(c.userID(), query)
	if err != nil {
		return s.storeError(e, err)
	}

	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry != nil {
			ids = append(ids, entry.ID)
		}
	}

	s.writeJSON(e, http.StatusOK, entryIDsResponse{EntryIDs: ids})
	return nil
}

// getEntryHandler serves `GET /v1/entries/{entryID}`.
func (s *Server) getEntryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entry, err := s.store.EntryByID(c.userID(), pathParam(e, "entryID"))
	if err != nil || entry == nil {
		s.writeEntryLookupError(e, err)
		return nil
	}

	// A single-entry read always carries the body: the caller asked for THIS
	// entry, so the reason a listing omits it does not apply.
	s.writeJSON(e, http.StatusOK, entry)
	return nil
}

// feedEntryHandler serves `GET /v1/feeds/{feedID}/entries/{entryID}`.
//
// The feed is part of the PATH, so it is also part of the question: an entry id
// that belongs to another feed is not found here even when the caller owns both.
func (s *Server) feedEntryHandler(e *core.RequestEvent) error {
	return s.scopedEntryHandler(e, pathParam(e, "feedID"), "")
}

// categoryEntryHandler serves `GET /v1/categories/{categoryID}/entries/{entryID}`.
func (s *Server) categoryEntryHandler(e *core.RequestEvent) error {
	return s.scopedEntryHandler(e, "", pathParam(e, "categoryID"))
}

// scopedEntryHandler reads one entry, checking that it belongs to the scope.
func (s *Server) scopedEntryHandler(e *core.RequestEvent, feedID, categoryID string) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entry, err := s.store.EntryByID(c.userID(), pathParam(e, "entryID"))
	if err != nil || entry == nil {
		s.writeEntryLookupError(e, err)
		return nil
	}

	if feedID != "" && entry.FeedID != feedID {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	if categoryID != "" {
		feed, feedErr := s.store.FeedByID(c.userID(), entry.FeedID)
		if feedErr != nil || feed == nil || feed.Category == nil || feed.Category.ID != categoryID {
			return s.apiError(e, http.StatusNotFound, "resource not found")
		}
	}

	s.writeJSON(e, http.StatusOK, entry)
	return nil
}

// writeEntryLookupError answers a failed entry read.
func (s *Server) writeEntryLookupError(e *core.RequestEvent, err error) {
	if err != nil && !errors.Is(err, errNotFound) {
		s.writeStoreError(e, err)
		return
	}
	s.writeError(e, http.StatusNotFound, "resource not found")
}

// entriesUpdateRequest is `PUT /v1/entries`.
//
// It is a BULK status change, which is what a client sends after scrolling past
// a page: one request names the ids and the new status.
type entriesUpdateRequest struct {
	EntryIDs []string `json:"entry_ids"`
	Status   string   `json:"status"`
}

// updateEntriesHandler serves `PUT /v1/entries`.
func (s *Server) updateEntriesHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	var body entriesUpdateRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	if len(body.EntryIDs) == 0 {
		return s.apiError(e, http.StatusBadRequest, "at least one entry ID is required")
	}

	// An empty status means "leave it alone": a client that only wants to mark
	// something read sends `status`, and one that sends nothing must not have
	// every named entry silently reset.
	if body.Status != "" {
		if _, err := s.store.SetEntriesStatus(c.userID(), body.EntryIDs, body.Status); err != nil {
			return s.storeError(e, err)
		}
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// entryUpdateRequest is `PUT /v1/entries/{entryID}`.
//
// It is upstream's content edit: the title and the body, as saved by the
// reader's edit form.
type entryUpdateRequest struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

// updateEntryHandler serves `PUT /v1/entries/{entryID}`.
func (s *Server) updateEntryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entry, err := s.store.EntryByID(c.userID(), pathParam(e, "entryID"))
	if err != nil || entry == nil {
		s.writeEntryLookupError(e, err)
		return nil
	}

	var body entryUpdateRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	entry.Title = body.Title
	entry.Content = body.Content
	if err := s.store.UpdateEntryTitleAndContent(entry); err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusOK, entry)
	return nil
}

// toggleStarredHandler serves `PUT /v1/entries/{entryID}/bookmark` and `/star`.
//
// Two paths, one handler: upstream kept the old spelling after renaming the
// feature from "star" to "bookmark", and both are live.
func (s *Server) toggleStarredHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if err := s.store.ToggleStarred(c.userID(), pathParam(e, "entryID")); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// shareEntryHandler serves `POST /v1/entries/{entryID}/share`.
func (s *Server) shareEntryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entryID := pathParam(e, "entryID")
	if _, err := s.store.EntryByID(c.userID(), entryID); err != nil {
		s.writeEntryLookupError(e, err)
		return nil
	}

	code, _, err := s.store.EntryShareCode(c.userID(), entryID)
	if err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusOK, sharedEntryResponse{ShareCode: code})
	return nil
}

// unshareEntryHandler serves `DELETE /v1/entries/{entryID}/share`.
func (s *Server) unshareEntryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if err := s.store.UnshareEntry(c.userID(), pathParam(e, "entryID")); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// saveEntryHandler serves `POST /v1/entries/{entryID}/save`.
//
// Upstream stores a reader's edit of a scraped article so the next refresh does
// not overwrite it. This port stores the same edit; what it cannot do is record
// WHY the entry was edited, because upstream's separate `enclosures` progression
// table has no equivalent here.
func (s *Server) saveEntryHandler(e *core.RequestEvent) error {
	return s.updateEntryHandler(e)
}

// flushHistoryHandler serves `PUT`/`DELETE /v1/flush-history`.
func (s *Server) flushHistoryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if err := s.store.FlushHistory(c.userID()); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}
