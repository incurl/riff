package ui

import (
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
func (s *Server) updateEntriesStatusHandler(e *core.RequestEvent) error {
	if !s.checkFormCSRF(e) {
		return e.ForbiddenError("invalid CSRF token", nil)
	}
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	if err := e.Request.ParseForm(); err != nil {
		return e.BadRequestError("invalid form", nil)
	}

	status := e.Request.PostFormValue("status")
	if status != model.EntryStatusRead && status != model.EntryStatusUnread {
		return e.BadRequestError("invalid status", nil)
	}

	// `entry_ids` is the repeated field the forms emit. An empty list is a
	// no-op rather than an error: a page with no entries still renders the form.
	entryIDs := e.Request.PostForm["entry_ids"]
	if len(entryIDs) > 0 {
		if _, err := s.store.SetEntriesStatus(user.ID, entryIDs, status); err != nil {
			return e.InternalServerError(err.Error(), nil)
		}
	}

	return e.Redirect(http.StatusFound, s.backTo(e))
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
