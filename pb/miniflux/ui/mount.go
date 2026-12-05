package ui

import (
	"net/http"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
)

// Mount registers the UI's routes beneath the module's prefix.
//
// # Every pattern carries a method
//
// Go's ServeMux (which PocketBase's router wraps) panics when two overlapping
// patterns are registered without one being strictly more specific, and riff's
// SPA catch-all is a METHOD-LESS "/{path...}". A method-less "/flux/{path...}"
// would be its sibling rather than its child and the process would not start.
//
// # What is mounted, and what is not
//
// The READING surface is here. The administrative screens are not, because the
// tables they edit no longer exist in this port: users, API keys, sessions,
// WebAuthn and the integrations are PocketBase's or are deferred. A sidebar link
// to a screen that is not mounted falls through to the SPA catch-all — which is
// a confusing page rather than an error, so the navigation that remains is the
// navigation that works.
func (s *Server) Mount(r *router.Router[*core.RequestEvent]) {
	prefix := s.opts.BasePath

	// --- the static assets -------------------------------------------
	s.mountStatic(r)

	// --- sessions ----------------------------------------------------
	r.GET(prefix+"/login", s.loginHandler)
	r.POST(prefix+"/login", s.loginSubmit)
	r.POST(prefix+"/logout", s.logoutHandler)

	// --- the front door ----------------------------------------------
	// `/flux` and `/flux/` send the reader to their unread list, which is what
	// a feed reader's home page is. A signed-out reader is redirected onward to
	// the login page by the unread handler itself.
	r.GET(prefix, s.rootHandler)
	r.GET(prefix+"/", s.rootHandler)

	// --- the reading pages -------------------------------------------
	r.GET(prefix+"/unread", s.unreadHandler)
	r.GET(prefix+"/history", s.historyHandler)
	r.GET(prefix+"/starred", s.starredHandler)
	r.GET(prefix+"/search", s.searchHandler)
	r.GET(prefix+"/entry/{entryID}", s.plainEntryHandler)
	// A shared entry, PUBLIC: the code is the credential and the reader who
	// received the link has no account.
	r.GET(prefix+"/share/{shareCode}", s.sharedEntryHandler)
	// The tag pages. The path segment is the tag NAME (URL-encoded), because a tag
	// here is a string in the entry's JSON array rather than a row with an id.
	r.GET(prefix+"/tags/{tagName}/entries/all", s.tagEntriesPageHandler)
	r.GET(prefix+"/tags/{tagName}/entry/{entryID}", s.tagEntryHandler)

	// --- entry actions -----------------------------------------------
	// Upstream mounts these as POSTs from the list pages' forms. They redirect
	// back, so a reader without JavaScript still gets the behaviour.
	r.POST(prefix+"/entry/star/{entryID}", s.toggleStarHandler)
	r.POST(prefix+"/entry/status", s.updateEntriesStatusHandler)
	r.POST(prefix+"/entry/share/{entryID}", s.shareEntryHandler)
	r.POST(prefix+"/entry/unshare/{entryID}", s.unshareEntryHandler)

	// --- the OPML tool (requirement 10) ------------------------------
	r.GET(prefix+"/export", s.opmlExportHandler)
	r.GET(prefix+"/import", s.opmlImportPageHandler)
	r.POST(prefix+"/upload", s.opmlUploadHandler)

	// --- the management pages ----------------------------------------
	// These are the sidebar's remaining destinations. They are mounted because
	// a link that is not answers with the SPA shell: a reader clicking "Feeds"
	// would land in an unrelated application, which reads as a broken UI.
	r.GET(prefix+"/feeds", s.feedsHandler)

	// The feed list's own links, and the entry pages every list links to.
	//
	// These are the ones a reader reaches by clicking an ARTICLE, which is the
	// whole point of the reader — the lists rendered and every title in them went
	// nowhere.
	r.GET(prefix+"/feed/{feedID}/edit", s.feedEditPageHandler)
	r.POST(prefix+"/feed/{feedID}/update", s.feedUpdateHandler)
	r.POST(prefix+"/feed/{feedID}/remove", s.feedRemoveHandler)
	r.POST(prefix+"/feed/{feedID}/refresh", s.feedRefreshHandler)
	r.POST(prefix+"/feed/{feedID}/mark-all-as-read", s.feedMarkReadHandler)
	r.GET(prefix+"/feed/{feedID}/entries", s.feedEntriesPageHandler)
	r.GET(prefix+"/feed/{feedID}/entry/{entryID}", s.feedEntryHandler)
	r.GET(prefix+"/feed-icon/{iconID}", s.feedIconHandler)
	r.POST(prefix+"/feeds/refresh", s.feedsRefreshHandler)
	r.POST(prefix+"/mark-all-as-read", s.markAllAsReadHandler)

	// One entry, in the scope of the list it was opened from. Upstream keeps a
	// spelling per list because the page's previous/next arrows must stay inside
	// that list.
	r.GET(prefix+"/unread/entry/{entryID}", s.unreadEntryHandler)
	r.GET(prefix+"/history/entry/{entryID}", s.historyEntryHandler)
	r.GET(prefix+"/starred/entry/{entryID}", s.starredEntryHandler)
	r.GET(prefix+"/search/entry/{entryID}", s.searchEntryHandler)
	r.GET(prefix+"/category/{categoryID}/entry/{entryID}", s.categoryEntryHandler)

	// The remaining scoped spellings the entry lists build: the same entry seen
	// through the unread or starred view of a feed or a category, and the "all"
	// spelling of a scoped list (an empty status means every entry).
	r.GET(prefix+"/unread/feed/{feedID}/entry/{entryID}", s.feedEntryHandler)
	r.GET(prefix+"/unread/category/{categoryID}/entry/{entryID}", s.categoryEntryHandler)
	r.GET(prefix+"/starred/category/{categoryID}/entry/{entryID}", s.categoryEntryHandler)
	r.GET(prefix+"/feed/{feedID}/entries/all", s.feedEntriesPageHandler)
	r.GET(prefix+"/category/{categoryID}/entries/all", s.categoryEntriesPageHandler)

	// Two small routes the page shell itself references on every load: the PWA
	// manifest, and the offline fallback that the service worker shows.
	r.GET(prefix+"/offline", s.offlineHandler)

	// The entry page's action buttons. All POST, because the page script sends
	// them with `sendPOSTRequest` and an `X-Csrf-Token` header.
	r.POST(prefix+"/history/flush", s.historyFlushHandler)

	// The entry page's two fetch/save buttons. Both answer JSON, because the page
	// script reads the body: the scraper swaps `.entry-content` in place.
	r.POST(prefix+"/entry/download/{entryID}", s.entryDownloadHandler)
	r.POST(prefix+"/entry/enclosure/{entryID}/save-progression", s.enclosureProgressionHandler)
	r.GET(prefix+"/categories", s.categoriesHandler)

	// The category list's own links: create, rename, remove, and the two pages
	// scoped to one category. Every one of them was missing, and an unmounted
	// path under /flux/ answers the reader's root handler instead of a 404 — so
	// "Add category" looked like a button that does nothing.
	r.GET(prefix+"/category/create", s.createCategoryPageHandler)
	r.POST(prefix+"/category/save", s.createCategoryHandler)
	r.GET(prefix+"/category/{categoryID}/edit", s.editCategoryPageHandler)
	r.POST(prefix+"/category/{categoryID}/update", s.updateCategoryHandler)
	r.POST(prefix+"/category/{categoryID}/remove", s.removeCategoryHandler)
	r.POST(prefix+"/category/{categoryID}/mark-all-as-read", s.markCategoryReadHandler)
	r.GET(prefix+"/category/{categoryID}/entries", s.categoryEntriesPageHandler)
	r.GET(prefix+"/category/{categoryID}/feeds", s.categoryFeedsPageHandler)
	r.GET(prefix+"/category/{categoryID}/entries/starred", s.categoryStarredPageHandler)
	r.POST(prefix+"/category/{categoryID}/entries/refresh", s.categoryRefreshHandler)
	r.POST(prefix+"/category/{categoryID}/feeds/refresh", s.categoryRefreshHandler)
	r.POST(prefix+"/category/{categoryID}/feed/{feedID}/remove", s.categoryFeedRemoveHandler)
	r.POST(prefix+"/category/{categoryID}/feed/{feedID}/mark-all-as-read", s.categoryFeedMarkReadHandler)
	r.GET(prefix+"/settings", s.settingsHandler)
	// The settings FORM posts to the same path it was rendered from. Without this
	// the submit fell through to the module root handler and every preference
	// reverted silently, which is what "settings do not persist" looked like.
	r.POST(prefix+"/settings", s.settingsSubmit)

	// The API-keys pages. A key is a personal access token, so the reader sees ONE
	// list of credentials rather than a Miniflux key beside the SPA's tokens.
	r.GET(prefix+"/keys", s.keysPageHandler)
	r.GET(prefix+"/keys/create", s.createAPIKeyPageHandler)
	r.POST(prefix+"/keys/save", s.saveAPIKeyHandler)
	r.POST(prefix+"/keys/{keyID}/delete", s.deleteAPIKeyHandler)
	r.GET(prefix+"/subscribe", s.subscribeHandler)
	r.POST(prefix+"/subscribe", s.subscribeSubmit)

	// --- About -------------------------------------------------------
	r.GET(prefix+"/about", s.aboutHandler)
}

// rootHandler sends the reader to the front page.
//
// A signed-out reader is sent to the login page rather than shown an empty
// unread list, because an empty list looks like "no news" rather than "not
// signed in".
func (s *Server) rootHandler(e *core.RequestEvent) error {
	if s.currentUser(e) == nil {
		return e.Redirect(http.StatusFound, s.routePath("/login"))
	}
	return e.Redirect(http.StatusFound, s.routePath("/unread"))
}

// aboutHandler renders the About page.
//
// It is public: it names the software and its version, which is what an
// operator needs to see without signing in.
func (s *Server) aboutHandler(e *core.RequestEvent) error {
	user := s.currentUser(e)

	view := s.newView(e, user)
	view.Set("menu", "about")
	view.Set("version", s.opts.Version)
	if user != nil {
		view.Set("countUnread", countUnread(s, user.ID))
	}

	return view.render("about")
}
