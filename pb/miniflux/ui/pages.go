package ui

import (
	"net/http"
	"strconv"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The reading pages.
//
// unread, history, starred and search are ONE implementation with a different
// filter and menu label, which is upstream's structure too: they are the same
// list with a different WHERE clause, and four copies would be four places for
// the pagination arithmetic to drift.

// defaultEntriesPerPage is the page size when a reader's preference is unset.
const defaultEntriesPerPage = 100

// entryListPage is the shared shape of the four list pages.
type entryListPage struct {
	// name is the template to render (`unread_entries`, `history_entries`, …).
	name string
	// menu is the sidebar item to highlight.
	menu string
	// route is the base path the pagination links point at.
	route string
	// query is the filter, without its paging.
	query model.EntryQuery
	// extra carries the page-specific values a template reads beyond the
	// shared list ones — `category_entries` needs `.category`, for example.
	extra map[string]any
}

// renderEntryList renders one of the list pages.
func (s *Server) renderEntryList(e *core.RequestEvent, page entryListPage) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	perPage := user.EntriesPerPage
	if perPage <= 0 {
		perPage = defaultEntriesPerPage
	}

	offset := queryInt(e, "offset", 0)

	query := page.query
	query.Order = user.EntryOrder
	query.Direction = user.EntryDirection
	query.Offset = offset
	query.Limit = perPage
	query.GloballyVisibleOnly = true
	// The list pages render a snippet, so the body is not transferred: it is
	// the largest column by far and a page of 100 of them is most of the bytes.
	query.WithContent = false

	entries, err := s.store.Entries(user.ID, query)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	total, err := s.store.CountEntries(user.ID, query)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	// An offset past the end happens when a reader marks the last page read and
	// then refreshes. Wrapping to the first page is upstream's behaviour and is
	// the useful one: the reader wanted to see entries, not an empty list.
	if offset >= total && total > 0 {
		offset = 0
		query.Offset = 0
		entries, err = s.store.Entries(user.ID, query)
		if err != nil {
			return e.InternalServerError(err.Error(), nil)
		}
	}

	view := s.newView(e, user)
	view.Set("entries", entries)
	view.Set("menu", page.menu)
	// The page header renders the total at the top level, and the pagination
	// controls read it off the pagination struct: the same number, read in two
	// places the template does not share.
	view.Set("total", total)
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("pagination", getPagination(s.routePath(page.route), total, offset, perPage))

	for name, value := range page.extra {
		view.Set(name, value)
	}

	return view.render(page.name)
}

// countUnread returns the reader's unread total, or 0 on a read failure.
//
// A failure here must not stop the page: the unread count is a sidebar number,
// and serving the list without it is better than serving nothing.
func countUnread(s *Server, userID string) int {
	count, err := s.store.CountEntries(userID, model.EntryQuery{
		Status:              model.EntryStatusUnread,
		GloballyVisibleOnly: true,
		Limit:               model.MaxEntryLimit,
	})
	if err != nil {
		return 0
	}
	return count
}

// unreadHandler renders the unread list.
func (s *Server) unreadHandler(e *core.RequestEvent) error {
	return s.renderEntryList(e, entryListPage{
		name:  "unread_entries",
		menu:  "unread",
		route: "/unread",
		query: model.EntryQuery{Status: model.EntryStatusUnread},
	})
}

// historyHandler renders the read list.
func (s *Server) historyHandler(e *core.RequestEvent) error {
	return s.renderEntryList(e, entryListPage{
		name:  "history_entries",
		menu:  "history",
		route: "/history",
		query: model.EntryQuery{Status: model.EntryStatusRead},
	})
}

// starredHandler renders the bookmarked list.
func (s *Server) starredHandler(e *core.RequestEvent) error {
	starred := true
	return s.renderEntryList(e, entryListPage{
		name:  "starred_entries",
		menu:  "starred",
		route: "/starred",
		query: model.EntryQuery{Starred: &starred},
	})
}

// searchHandler renders a search.
func (s *Server) searchHandler(e *core.RequestEvent) error {
	term := e.Request.URL.Query().Get("q")

	page := entryListPage{
		name:  "search",
		menu:  "search",
		route: "/search",
		query: model.EntryQuery{Search: term},
	}

	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	// Search has its own renderer because the page echoes the term back into the
	// box, and because the pagination links must carry it — a "next page" that
	// dropped the query would silently become a browse of everything.
	perPage := user.EntriesPerPage
	if perPage <= 0 {
		perPage = defaultEntriesPerPage
	}
	offset := queryInt(e, "offset", 0)

	query := page.query
	query.Order = user.EntryOrder
	query.Direction = user.EntryDirection
	query.Offset = offset
	query.Limit = perPage

	entries, err := s.store.Entries(user.ID, query)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	total, err := s.store.CountEntries(user.ID, query)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	pager := getPagination(s.routePath(page.route), total, offset, perPage)
	pager.SearchQuery = term

	view := s.newView(e, user)
	view.Set("entries", entries)
	view.Set("menu", page.menu)
	view.Set("total", total)
	view.Set("searchQuery", term)
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("pagination", pager)

	return view.render(page.name)
}

// entryHandler renders one entry.
//
// ?markAsRead=false is the entry page's own link from a list: the reader may
// want to open an entry without it leaving the unread list.
func (s *Server) entryHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	entryID := e.Request.PathValue("entryID")
	entry, err := s.store.EntryByID(user.ID, entryID)
	if err != nil {
		return e.NotFoundError("entry not found", nil)
	}

	// Marking read happens on VIEW unless the reader asked otherwise, and only
	// when their own preference says so — an entry with a playable enclosure is
	// left unread until the media finishes, which is what
	// ShouldMarkAsReadOnView encodes.
	if e.Request.URL.Query().Get("markAsRead") != "false" && entry.ShouldMarkAsReadOnView(user) {
		if _, err := s.store.SetEntriesStatus(user.ID, []string{entry.ID}, model.EntryStatusRead); err != nil {
			return e.InternalServerError(err.Error(), nil)
		}
		entry.Status = model.EntryStatusRead
	}

	view := s.newView(e, user)
	view.Set("entry", entry)
	view.Set("menu", "")
	view.Set("countUnread", countUnread(s, user.ID))

	return view.render("entry")
}

// queryInt reads an integer query parameter, defaulting on anything unparseable.
//
// A bad offset must not be a 400: a stale bookmark or a hand-edited URL should
// land on the first page, not on an error page.
func queryInt(e *core.RequestEvent, name string, fallback int) int {
	raw := e.Request.URL.Query().Get(name)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return fallback
	}
	return value
}

// ensure net/http is used (the handlers return errors, not status codes).
var _ = http.StatusOK
