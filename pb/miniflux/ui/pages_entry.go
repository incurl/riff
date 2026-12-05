package ui

import (
	"net/url"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The entry detail page, and the actions its buttons post to.
//
// # Why this page matters more than the others
//
// EVERY entry list links here — `/unread/entry/{id}`, `/starred/entry/{id}`,
// `/feed/{id}/entry/{id}`, `/category/{id}/entry/{id}`. Without it a reader can
// see their articles and cannot open one, which is the whole point of a feed
// reader.
//
// # The scoped spellings are not decoration
//
// Upstream keeps a different URL per list because the page's PREVIOUS/NEXT links
// must stay inside the list the reader was reading: moving to the next unread
// article must not silently drop them into the whole archive. So each spelling
// carries a scope, and the neighbours are computed from that scope.

// entryScope is the list an entry page was opened from.
type entryScope struct {
	// menu is the sidebar item to highlight.
	menu string
	// route builds the URL of another entry in this same scope.
	route func(entryID string) string
	// query is the filter that defines the list.
	query model.EntryQuery
}

// neighbourWindow bounds how far the page looks for the previous/next entry.
//
// Neighbours are found by scanning the scope and locating this entry in it, which
// is one query rather than two clever ones. The bound is what keeps "one query"
// from meaning "the whole archive": a reader past this many articles simply gets
// no arrow, which is what an unreachable neighbour would give them anyway.
const neighbourWindow = 200

// entryPageHandler renders one entry, in a scope.
func (s *Server) entryPageHandler(e *core.RequestEvent, scope entryScope) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	entry, err := s.store.EntryByID(user.ID, pathValue(e, "entryID"))
	if err != nil || entry == nil {
		return e.NotFoundError("This entry does not exist.", nil)
	}

	// Marking read happens on VIEW unless the reader asked otherwise, and only
	// when their own preference says so. An entry with a playable enclosure stays
	// unread until the media finishes, which is what ShouldMarkAsReadOnView
	// encodes — that rule lives here rather than in each handler so the six
	// scoped routes cannot disagree about it.
	if e.Request.URL.Query().Get("markAsRead") != "false" && entry.ShouldMarkAsReadOnView(user) {
		if _, statusErr := s.store.SetEntriesStatus(user.ID, []string{entry.ID}, model.EntryStatusRead); statusErr != nil {
			return e.InternalServerError(statusErr.Error(), nil)
		}
		entry.Status = model.EntryStatusRead
	}

	prev, next := s.entryNeighbours(user.ID, scope, entry.ID)

	view := s.newView(e, user)
	view.Set("menu", scope.menu)
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("entry", entry)

	if prev != nil {
		view.Set("prevEntry", prev)
		view.Set("prevEntryRoute", scope.route(prev.ID))
	}
	if next != nil {
		view.Set("nextEntry", next)
		view.Set("nextEntryRoute", scope.route(next.ID))
	}

	// The pagination partial builds its query string from these, and an unset
	// value would break the `dict` it is handed.
	view.Set("searchQuery", strings.TrimSpace(e.Request.URL.Query().Get("q")))
	view.Set("searchUnreadOnly", e.Request.URL.Query().Get("unread") != "")

	return view.render("entry")
}

// entryNeighbours returns the entries before and after this one in the scope.
//
// The scan is content-free on purpose: the neighbours only supply an id and a
// title for the arrow, and loading a few hundred article bodies to draw two links
// would be the most expensive thing on the page.
func (s *Server) entryNeighbours(userID string, scope entryScope, entryID string) (*model.Entry, *model.Entry) {
	query := scope.query
	query.Limit = neighbourWindow
	query.WithContent = false
	query.GloballyVisibleOnly = true

	entries, err := s.store.Entries(userID, query)
	if err != nil {
		return nil, nil
	}

	for index, entry := range entries {
		if entry == nil || entry.ID != entryID {
			continue
		}

		var prev, next *model.Entry
		if index > 0 {
			prev = entries[index-1]
		}
		if index+1 < len(entries) {
			next = entries[index+1]
		}
		return prev, next
	}

	// The entry is not in the window — it is older than the bound, or the scope's
	// filter excludes it (a read entry opened from the unread list, say). No
	// arrows, and no error: the page still renders.
	return nil, nil
}

// The six scoped entry routes.

func (s *Server) unreadEntryHandler(e *core.RequestEvent) error {
	return s.entryPageHandler(e, entryScope{
		menu:  "unread",
		route: func(id string) string { return s.routePath("/unread/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", Status: model.EntryStatusUnread},
	})
}

func (s *Server) historyEntryHandler(e *core.RequestEvent) error {
	return s.entryPageHandler(e, entryScope{
		menu:  "history",
		route: func(id string) string { return s.routePath("/history/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", Status: model.EntryStatusRead},
	})
}

func (s *Server) starredEntryHandler(e *core.RequestEvent) error {
	starred := true
	return s.entryPageHandler(e, entryScope{
		menu:  "starred",
		route: func(id string) string { return s.routePath("/starred/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", Starred: &starred},
	})
}

func (s *Server) searchEntryHandler(e *core.RequestEvent) error {
	return s.entryPageHandler(e, entryScope{
		menu:  "search",
		route: func(id string) string { return s.routePath("/search/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", Search: e.Request.URL.Query().Get("q")},
	})
}

func (s *Server) feedEntryHandler(e *core.RequestEvent) error {
	feedID := pathValue(e, "feedID")
	return s.entryPageHandler(e, entryScope{
		menu:  "feeds",
		route: func(id string) string { return s.routePath("/feed/" + feedID + "/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", FeedID: feedID},
	})
}

func (s *Server) categoryEntryHandler(e *core.RequestEvent) error {
	categoryID := pathValue(e, "categoryID")
	return s.entryPageHandler(e, entryScope{
		menu:  "categories",
		route: func(id string) string { return s.routePath("/category/" + categoryID + "/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", CategoryID: categoryID},
	})
}

// The actions the entry page's buttons post to.
//
// They are all `sendPOSTRequest` targets (the page's JavaScript sends
// `X-Csrf-Token`), and they answer with a redirect or an empty 204 rather than
// JSON: the page reloads or the button flips, and a JSON body would be rendered
// as the next page of an ordinary form.

// historyFlushHandler deletes the reader's read entries.
func (s *Server) historyFlushHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/history")
	}

	if err := s.store.FlushHistory(user.ID); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return s.redirectBack(e, "/history")
}

// markAllAsReadHandler marks everything read, from a list page's button.
func (s *Server) markAllAsReadHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/unread")
	}

	if err := s.store.MarkAllAsRead(user.ID); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return s.redirectBack(e, "/unread")
}

// plainEntryHandler serves the bare `/entry/{entryID}` spelling.
//
// It is the URL a share link and the action handlers redirect to, so it has no
// list to be scoped to: no sidebar item is highlighted and there are no
// previous/next arrows, because there is no sequence to be in the middle of.
func (s *Server) plainEntryHandler(e *core.RequestEvent) error {
	return s.entryPageHandler(e, entryScope{
		menu:  "",
		route: func(id string) string { return s.routePath("/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc"},
	})
}

// sharedEntryHandler serves a shared entry publicly, by its code.
//
// # It is PUBLIC on purpose, and the code is the whole credential
//
// The reader shared this to give somebody a link. Requiring a sign-in would make
// the link useless to the person it was sent to. The code is 32 random bytes, and
// the store's lookup is by code alone — there is no account to check against,
// which is why the code must be unguessable rather than merely long.
//
// Nothing else is exposed: the page renders one entry and offers no sidebar (the
// reader is not signed in) and no previous/next (there is no list to be in).
func (s *Server) sharedEntryHandler(e *core.RequestEvent) error {
	entry, err := s.store.EntryByShareCode(pathValue(e, "shareCode"))
	if err != nil || entry == nil {
		return e.NotFoundError("This shared entry does not exist.", nil)
	}

	view := s.newView(e, s.currentUser(e))
	view.Set("menu", "")
	view.Set("entry", entry)
	view.Set("searchQuery", "")
	view.Set("searchUnreadOnly", false)

	return view.render("entry")
}

// The tag pages.
//
// # A tag is a name in the path, not a record id
//
// Upstream models tags as rows and links them by id. Here a tag is a string in an
// entry's `tags` JSON array, so the path segment is the NAME (URL-encoded). That is
// also why the query gained a membership test on that column rather than a join.

// tagEntriesPageHandler lists the entries carrying one tag.
func (s *Server) tagEntriesPageHandler(e *core.RequestEvent) error {
	tag := pathValue(e, "tagName")

	return s.renderEntryList(e, entryListPage{
		name:  "tag_entries",
		route: "/tags/" + url.PathEscape(tag) + "/entries/all",
		menu:  "",
		query: model.EntryQuery{Tag: tag, Status: e.Request.URL.Query().Get("status")},
		extra: map[string]any{"tagName": tag},
	})
}

// tagEntryHandler renders one entry, scoped to a tag.
func (s *Server) tagEntryHandler(e *core.RequestEvent) error {
	tag := pathValue(e, "tagName")

	return s.entryPageHandler(e, entryScope{
		menu:  "",
		route: func(id string) string { return s.routePath("/tags/" + url.PathEscape(tag) + "/entry/" + id) },
		query: model.EntryQuery{Order: "published_at", Direction: "desc", Tag: tag},
	})
}
