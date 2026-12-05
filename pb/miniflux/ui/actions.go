package ui

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The actions the list pages and the entry page post.
//
// Each answers with a REDIRECT rather than JSON, because they are form posts from
// a page: the reader keeps working with JavaScript disabled, and a browser that
// reloaded on the same URL would re-post on every refresh.

// toggleStarHandler flips one entry's bookmark.
func (s *Server) toggleStarHandler(e *core.RequestEvent) error {
	if !s.checkFormCSRF(e) {
		return e.ForbiddenError("invalid CSRF token", nil)
	}
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	entryID := e.Request.PathValue("entryID")
	if err := s.store.ToggleStarred(user.ID, entryID); err != nil {
		return e.NotFoundError("entry not found", nil)
	}

	return e.Redirect(http.StatusFound, s.backTo(e))
}

// updateEntriesStatusHandler marks a set of entries read or unread.
//
// The list pages post the WHOLE VISIBLE SET, which is how "mark all as read"
// works without a second endpoint: the form carries the ids it rendered.
// updateEntriesStatusHandler sets the read state of a set of entries.
//
// # The wire format is the SCRIPT's, and it is JSON both ways
//
// `app.js::updateEntriesStatus` sends `{entry_ids: [...], status: "read"}` as a JSON
// body and reads the response as a bare NUMBER — the count of entries that actually
// changed — which it uses to adjust the unread counter without a reload. A handler
// that reads FORM values sees an empty status and answers 400, and one that
// redirects gives the script HTML where it expects a number; either way the entry
// stays unread on screen, which is what "entries read not marked accordingly"
// looked like.
//
// The ids are STRINGS here. Upstream's script parsed them as integers, so
// `parseInt("jpz1bx2a0itw5h2", 10)` was NaN — JSON `null` — and the server was
// asked to mark an entry that does not exist. Both halves had to change; this is the
// handler's.
func (s *Server) updateEntriesStatusHandler(e *core.RequestEvent) error {
	if !s.checkFormCSRF(e) {
		return e.ForbiddenError("invalid CSRF token", nil)
	}
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	var body struct {
		EntryIDs []string `json:"entry_ids"`
		Status   string   `json:"status"`
	}
	if decodeErr := json.NewDecoder(e.Request.Body).Decode(&body); decodeErr != nil {
		return e.BadRequestError("invalid request body", nil)
	}

	if body.Status != model.EntryStatusRead && body.Status != model.EntryStatusUnread {
		return e.BadRequestError("invalid status", nil)
	}

	// An empty list is a no-op rather than an error: a page with no entries still
	// renders the control, and the answer is legitimately zero.
	changed, err := s.store.SetEntriesStatus(user.ID, body.EntryIDs, body.Status)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	// A bare number, because that is what the script reads.
	s.writeJSON(e, http.StatusOK, changed)
	return nil
}

// shareEntryHandler mints an entry's share link.
func (s *Server) shareEntryHandler(e *core.RequestEvent) error {
	if !s.checkFormCSRF(e) {
		return e.ForbiddenError("invalid CSRF token", nil)
	}
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	entryID := e.Request.PathValue("entryID")
	if _, _, err := s.store.EntryShareCode(user.ID, entryID); err != nil {
		return e.NotFoundError("entry not found", nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/entry/"+entryID))
}

// unshareEntryHandler revokes an entry's share link.
func (s *Server) unshareEntryHandler(e *core.RequestEvent) error {
	if !s.checkFormCSRF(e) {
		return e.ForbiddenError("invalid CSRF token", nil)
	}
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	entryID := e.Request.PathValue("entryID")
	if err := s.store.UnshareEntry(user.ID, entryID); err != nil {
		return e.NotFoundError("entry not found", nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/entry/"+entryID))
}

// backTo returns the page the caller came from, or the unread list.
//
// The Referer is only honoured when it is a path on THIS instance: redirecting to
// whatever a header says is an open redirect, and a feed reader's pages are full
// of links to other sites.
func (s *Server) backTo(e *core.RequestEvent) string {
	referer := e.Request.Header.Get("Referer")
	if referer == "" {
		return s.routePath("/unread")
	}

	// A Referer is an absolute URL; only its path is usable, and only if it is
	// under the mount prefix.
	if index := strings.Index(referer, "://"); index >= 0 {
		rest := referer[index+3:]
		if slash := strings.Index(rest, "/"); slash >= 0 {
			referer = rest[slash:]
		} else {
			return s.routePath("/unread")
		}
	}

	if !strings.HasPrefix(referer, s.opts.BasePath) {
		return s.routePath("/unread")
	}
	return referer
}
