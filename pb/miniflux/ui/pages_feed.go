package ui

import (
	"net/http"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The feed pages and the actions the feed list posts to.

// feedEditPageHandler renders the feed settings form.
func (s *Server) feedEditPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	feed, err := s.store.FeedByID(user.ID, pathValue(e, "feedID"))
	if err != nil || feed == nil {
		return e.NotFoundError("This feed does not exist.", nil)
	}

	return s.renderEditFeed(e, user, feed, "")
}

// renderEditFeed renders the settings form, optionally with a message.
func (s *Server) renderEditFeed(e *core.RequestEvent, user *model.User, feed *model.Feed, message string) error {
	categories, err := s.store.Categories(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	view := s.newView(e, user)
	view.Set("menu", "feeds")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("feed", feed)
	view.Set("categories", categories)
	view.Set("defaultUserAgent", "")
	view.Set("form", map[string]any{
		"Title":                       feed.Title,
		"SiteURL":                     feed.SiteURL,
		"FeedURL":                     feed.FeedURL,
		"Description":                 feed.Description,
		"HideGlobally":                feed.HideGlobally,
		"NoMediaPlayer":               feed.NoMediaPlayer,
		"Disabled":                    feed.Disabled,
		"Username":                    feed.Username,
		"Password":                    feed.Password,
		"UserAgent":                   feed.UserAgent,
		"Cookie":                      feed.Cookie,
		"ScraperRules":                feed.ScraperRules,
		"RewriteRules":                feed.RewriteRules,
		"BlocklistRules":              feed.BlocklistRules,
		"KeeplistRules":               feed.KeeplistRules,
		"BlockFilterEntryRules":       feed.BlockFilterEntryRules,
		"KeepFilterEntryRules":        feed.KeepFilterEntryRules,
		"URLRewriteRules":             feed.URLRewriteRules,
		"IgnoreHTTPCache":             feed.IgnoreHTTPCache,
		"AllowSelfSignedCertificates": feed.AllowSelfSignedCertificates,
		"FetchViaProxy":               feed.FetchViaProxy,
		"DisableHTTP2":                feed.DisableHTTP2,
		"IgnoreEntryUpdates":          feed.IgnoreEntryUpdates,
		"Crawler":                     feed.Crawler,
	})
	if message != "" {
		view.Set("errorMessage", message)
	}

	return view.render("edit_feed")
}

// feedUpdateHandler saves the feed settings.
func (s *Server) feedUpdateHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	feed, err := s.store.FeedByID(user.ID, pathValue(e, "feedID"))
	if err != nil || feed == nil {
		return e.NotFoundError("This feed does not exist.", nil)
	}

	if !s.checkFormCSRF(e) {
		return s.renderEditFeed(e, user, feed, "invalid CSRF token")
	}

	form := e.Request.PostForm

	// Blank titles are REFUSED rather than written: the form marks them required,
	// and a feed with no title renders as an empty row a reader cannot identify.
	title := strings.TrimSpace(form.Get("title"))
	if title == "" {
		return s.renderEditFeed(e, user, feed, "The title is required.")
	}

	feed.Title = title
	feed.SiteURL = strings.TrimSpace(form.Get("site_url"))
	feed.Description = form.Get("description")
	feed.UserAgent = form.Get("user_agent")
	feed.Cookie = form.Get("cookie")
	feed.Username = form.Get("feed_username")
	feed.Password = form.Get("feed_password")
	feed.ScraperRules = form.Get("scraper_rules")
	feed.RewriteRules = form.Get("rewrite_rules")
	feed.BlocklistRules = form.Get("blocklist_rules")
	feed.KeeplistRules = form.Get("keeplist_rules")
	feed.BlockFilterEntryRules = form.Get("block_filter_entry_rules")
	feed.KeepFilterEntryRules = form.Get("keep_filter_entry_rules")
	feed.URLRewriteRules = form.Get("urlrewrite_rules")

	// Checkboxes: absent means unchecked, which is the browser's contract.
	feed.HideGlobally = form.Get("hide_globally") != ""
	feed.NoMediaPlayer = form.Get("no_media_player") != ""
	feed.Disabled = form.Get("disabled") != ""
	feed.IgnoreHTTPCache = form.Get("ignore_http_cache") != ""
	feed.AllowSelfSignedCertificates = form.Get("allow_self_signed_certificates") != ""
	feed.FetchViaProxy = form.Get("fetch_via_proxy") != ""
	feed.DisableHTTP2 = form.Get("disable_http2") != ""
	feed.IgnoreEntryUpdates = form.Get("ignore_entry_updates") != ""
	feed.Crawler = form.Get("crawler") != ""

	if categoryID := form.Get("category_id"); categoryID != "" && (feed.Category == nil || feed.Category.ID != categoryID) {
		category, categoryErr := s.store.Category(user.ID, categoryID)
		if categoryErr != nil || category == nil {
			return s.renderEditFeed(e, user, feed, "That category does not exist.")
		}
		feed.Category = category
	}

	if err := s.store.UpdateFeed(feed); err != nil {
		return s.renderEditFeed(e, user, feed, err.Error())
	}

	return e.Redirect(http.StatusFound, s.routePath("/feeds"))
}

// feedRemoveHandler deletes a feed and its entries.
func (s *Server) feedRemoveHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/feeds")
	}

	if err := s.store.RemoveFeed(user.ID, pathValue(e, "feedID")); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/feeds"))
}

// feedRefreshHandler enqueues one feed's poll.
func (s *Server) feedRefreshHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/feeds")
	}

	s.enqueueRefresh(user.ID, pathValue(e, "feedID"))
	return s.redirectBack(e, "/feeds")
}

// feedsRefreshHandler enqueues every feed of the reader.
func (s *Server) feedsRefreshHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/feeds")
	}

	s.enqueueRefresh(user.ID, "")
	return s.redirectBack(e, "/feeds")
}

// enqueueRefresh asks the module's queue to poll.
//
// A nil refresher means the module was mounted without a queue (a bare test app),
// so the button does nothing. In every real mount the module passes one.
func (s *Server) enqueueRefresh(userID, feedID string) {
	if s.opts.Refresher == nil {
		return
	}
	_ = s.opts.Refresher.RefreshFeed(userID, feedID)
}

// feedMarkReadHandler marks one feed's entries read.
func (s *Server) feedMarkReadHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/feeds")
	}

	if err := s.store.MarkFeedAsRead(user.ID, pathValue(e, "feedID"), beforeFromForm(e)); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return s.redirectBack(e, "/feeds")
}

// feedEntriesPageHandler lists one feed's entries.
func (s *Server) feedEntriesPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	feed, err := s.store.FeedByID(user.ID, pathValue(e, "feedID"))
	if err != nil || feed == nil {
		return e.NotFoundError("This feed does not exist.", nil)
	}

	return s.renderEntryList(e, entryListPage{
		name:  "feed_entries",
		route: "/feed/" + feed.ID + "/entries",
		menu:  "feeds",
		query: model.EntryQuery{FeedID: feed.ID, Status: e.Request.URL.Query().Get("status")},
		extra: map[string]any{"feed": feed},
	})
}

// feedIconHandler serves a feed's icon bytes.
//
// The URL is `/feed-icon/{iconID}` — a HYPHEN, not a slash — which is upstream's
// spelling and what both the feed list and the entry page build.
func (s *Server) feedIconHandler(e *core.RequestEvent) error {
	if _, ok := s.requireUser(e); !ok {
		return nil
	}

	icon, err := s.store.IconByID(pathValue(e, "iconID"))
	if err != nil || icon == nil || len(icon.Content) == 0 {
		return e.NotFoundError("This icon does not exist.", nil)
	}

	contentType := icon.MimeType
	if contentType == "" {
		contentType = "image/png"
	}
	e.Response.Header().Set("Content-Type", contentType)

	_, writeErr := e.Response.Write(icon.Content)
	return writeErr
}

// offlineHandler renders the page the service worker shows when the network is
// gone.
func (s *Server) offlineHandler(e *core.RequestEvent) error {
	view := s.newView(e, s.currentUser(e))
	return view.render("offline")
}
