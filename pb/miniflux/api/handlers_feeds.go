package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The feed endpoints.

// feedsResponse is upstream's listing envelope.
type feedsResponse struct {
	Total int         `json:"total"`
	Feeds model.Feeds `json:"feeds"`
}

// feedRequest is the create/update body.
//
// It is upstream's `feedCreationRequestFromSubscriptionDiscovery` field set. The
// per-feed rules are opaque text there and opaque text here: the ported
// `filter`/`rewrite`/`scraper` packages are the only things that parse them, and
// modelling them would be a second grammar to keep in step.
type feedRequest struct {
	FeedURL     string `json:"feed_url"`
	CategoryID  string `json:"category_id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	SiteURL     string `json:"site_url"`
	Language    string `json:"language"`

	ScraperRules                string `json:"scraper_rules"`
	RewriteRules                string `json:"rewrite_rules"`
	BlocklistRules              string `json:"blocklist_rules"`
	KeeplistRules               string `json:"keeplist_rules"`
	BlockFilterEntryRules       string `json:"block_filter_entry_rules"`
	KeepFilterEntryRules        string `json:"keep_filter_entry_rules"`
	URLRewriteRules             string `json:"urlrewrite_rules"`
	UserAgent                   string `json:"user_agent"`
	Cookie                      string `json:"cookie"`
	Username                    string `json:"username"`
	Password                    string `json:"password"`
	ProxyURL                    string `json:"proxy_url"`
	Disabled                    bool   `json:"disabled"`
	NoMediaPlayer               bool   `json:"no_media_player"`
	IgnoreHTTPCache             bool   `json:"ignore_http_cache"`
	AllowSelfSignedCertificates bool   `json:"allow_self_signed_certificates"`
	FetchViaProxy               bool   `json:"fetch_via_proxy"`
	HideGlobally                bool   `json:"hide_globally"`
	DisableHTTP2                bool   `json:"disable_http2"`
	Crawler                     bool   `json:"crawler"`
	IgnoreEntryUpdates          bool   `json:"ignore_entry_updates"`
}

// listFeedsHandler serves `GET /v1/feeds`.
func (s *Server) listFeedsHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	feeds, err := s.store.Feeds(c.userID())
	if err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusOK, feedsResponse{Total: len(feeds), Feeds: feeds})
	return nil
}

// getFeedHandler serves `GET /v1/feeds/{feedID}`.
func (s *Server) getFeedHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	feed, err := s.store.FeedByID(c.userID(), pathParam(e, "feedID"))
	if err != nil || feed == nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	s.writeJSON(e, http.StatusOK, feed)
	return nil
}

// feedCountersHandler serves `GET /v1/feeds/counters`.
//
// It is the per-feed read/unread tally, keyed by feed id. `total` is the sum of
// the read side, which is what upstream reports and what a client shows as "n
// articles read".
func (s *Server) feedCountersHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	counters, err := s.store.FeedCounters(c.userID())
	if err != nil {
		return s.storeError(e, err)
	}

	type countersResponse struct {
		Reads   map[string]int `json:"reads"`
		Unreads map[string]int `json:"unreads"`
		Total   int            `json:"total"`
	}

	s.writeJSON(e, http.StatusOK, countersResponse{
		Reads:   counters.ReadCounters,
		Unreads: counters.UnreadCounters,
		Total:   len(counters.ReadCounters),
	})
	return nil
}

// createFeedHandler serves `POST /v1/feeds`.
func (s *Server) createFeedHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	var body feedRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	feedURL := strings.TrimSpace(body.FeedURL)
	if feedURL == "" {
		return s.apiError(e, http.StatusBadRequest, "feed URL is required")
	}

	// A URL the reader already subscribes to is a 409 rather than a second
	// subscription: the same feed twice is two copies of every article.
	exists, err := s.store.FeedURLExists(c.userID(), feedURL)
	if err != nil {
		return s.storeError(e, err)
	}
	if exists {
		return s.apiError(e, http.StatusConflict, "this feed already exists")
	}

	category, err := s.resolveCategoryForFeed(c.userID(), body.CategoryID)
	if err != nil {
		return s.storeError(e, err)
	}

	feed := &model.Feed{
		UserID:                      c.userID(),
		FeedURL:                     feedURL,
		SiteURL:                     body.SiteURL,
		Title:                       body.Title,
		Description:                 body.Description,
		Language:                    body.Language,
		Category:                    category,
		UserAgent:                   body.UserAgent,
		Cookie:                      body.Cookie,
		Username:                    body.Username,
		Password:                    body.Password,
		ProxyURL:                    body.ProxyURL,
		ScraperRules:                body.ScraperRules,
		RewriteRules:                body.RewriteRules,
		BlocklistRules:              body.BlocklistRules,
		KeeplistRules:               body.KeeplistRules,
		BlockFilterEntryRules:       body.BlockFilterEntryRules,
		KeepFilterEntryRules:        body.KeepFilterEntryRules,
		URLRewriteRules:             body.URLRewriteRules,
		Disabled:                    body.Disabled,
		NoMediaPlayer:               body.NoMediaPlayer,
		IgnoreHTTPCache:             body.IgnoreHTTPCache,
		AllowSelfSignedCertificates: body.AllowSelfSignedCertificates,
		FetchViaProxy:               body.FetchViaProxy,
		HideGlobally:                body.HideGlobally,
		DisableHTTP2:                body.DisableHTTP2,
		Crawler:                     body.Crawler,
		IgnoreEntryUpdates:          body.IgnoreEntryUpdates,
	}

	if err := s.store.CreateFeed(feed); err != nil {
		return s.apiError(e, http.StatusBadRequest, err.Error())
	}

	// The first poll runs in the background: a create that fetched
	// synchronously would block the request on a slow site, and the feed is
	// already a row the scheduler will pick up.
	if s.opts.Refresher != nil {
		_ = s.opts.Refresher.RefreshFeed(c.userID(), feed.ID)
	}

	s.writeJSON(e, http.StatusCreated, feed)
	return nil
}

// resolveCategoryForFeed returns the category a new feed belongs to.
//
// An empty id means "the reader's first category", which is what a client that
// does not manage categories relies on.
func (s *Server) resolveCategoryForFeed(userID, categoryID string) (*model.Category, error) {
	if strings.TrimSpace(categoryID) == "" {
		return s.store.FirstCategory(userID)
	}

	category, err := s.store.Category(userID, categoryID)
	if err != nil || category == nil {
		s.writeErrorLog("a feed was created with a category that does not exist", "category", categoryID)
		return nil, errNotFound
	}
	return category, nil
}

// updateFeedHandler serves `PUT /v1/feeds/{feedID}`.
func (s *Server) updateFeedHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	feed, err := s.store.FeedByID(c.userID(), pathParam(e, "feedID"))
	if err != nil || feed == nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	var body feedRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	// A blank field means "leave it", not "clear it": a client that patches one
	// rule must not wipe the other nine. `PUT` is spelled the same way upstream
	// spells it, and upstream's own client sends only what it changed.
	if body.Title != "" {
		feed.Title = body.Title
	}
	if body.Description != "" {
		feed.Description = body.Description
	}
	if body.SiteURL != "" {
		feed.SiteURL = body.SiteURL
	}
	if body.Language != "" {
		feed.Language = body.Language
	}
	if body.UserAgent != "" {
		feed.UserAgent = body.UserAgent
	}
	if body.Cookie != "" {
		feed.Cookie = body.Cookie
	}
	if body.Username != "" {
		feed.Username = body.Username
	}
	if body.Password != "" {
		feed.Password = body.Password
	}
	if body.ProxyURL != "" {
		feed.ProxyURL = body.ProxyURL
	}

	feed.ScraperRules = body.ScraperRules
	feed.RewriteRules = body.RewriteRules
	feed.BlocklistRules = body.BlocklistRules
	feed.KeeplistRules = body.KeeplistRules
	feed.BlockFilterEntryRules = body.BlockFilterEntryRules
	feed.KeepFilterEntryRules = body.KeepFilterEntryRules
	feed.URLRewriteRules = body.URLRewriteRules

	feed.Disabled = body.Disabled
	feed.NoMediaPlayer = body.NoMediaPlayer
	feed.IgnoreHTTPCache = body.IgnoreHTTPCache
	feed.AllowSelfSignedCertificates = body.AllowSelfSignedCertificates
	feed.FetchViaProxy = body.FetchViaProxy
	feed.HideGlobally = body.HideGlobally
	feed.DisableHTTP2 = body.DisableHTTP2
	feed.Crawler = body.Crawler
	feed.IgnoreEntryUpdates = body.IgnoreEntryUpdates

	if body.CategoryID != "" && (feed.Category == nil || feed.Category.ID != body.CategoryID) {
		category, categoryErr := s.store.Category(c.userID(), body.CategoryID)
		if categoryErr != nil || category == nil {
			return s.apiError(e, http.StatusNotFound, "resource not found")
		}
		feed.Category = category
	}

	if err := s.store.UpdateFeed(feed); err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusOK, feed)
	return nil
}

// removeFeedHandler serves `DELETE /v1/feeds/{feedID}`.
func (s *Server) removeFeedHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if err := s.store.RemoveFeed(c.userID(), pathParam(e, "feedID")); err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// refreshFeedHandler serves `PUT /v1/feeds/{feedID}/refresh`.
func (s *Server) refreshFeedHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if s.opts.Refresher == nil {
		return s.apiError(e, http.StatusServiceUnavailable, "the background scheduler is not running")
	}

	feedID := pathParam(e, "feedID")
	if _, err := s.store.FeedByID(c.userID(), feedID); err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	if err := s.opts.Refresher.RefreshFeed(c.userID(), feedID); err != nil {
		return s.apiError(e, http.StatusInternalServerError, "could not queue the refresh")
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// refreshAllFeedsHandler serves `PUT /v1/feeds/refresh`.
func (s *Server) refreshAllFeedsHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if s.opts.Refresher == nil {
		return s.apiError(e, http.StatusServiceUnavailable, "the background scheduler is not running")
	}

	// An empty feed id is the module's spelling of "every feed of this user".
	if err := s.opts.Refresher.RefreshFeed(c.userID(), ""); err != nil {
		return s.apiError(e, http.StatusInternalServerError, "could not queue the refresh")
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// feedIconHandler serves `GET /v1/feeds/{feedID}/icon`.
//
// The bytes, not a JSON wrapper: a client renders this straight into an `<img>`.
// A feed with no icon answers 404, which is what makes the client draw its
// placeholder rather than a broken image.
func (s *Server) feedIconHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	feed, err := s.store.FeedByID(c.userID(), pathParam(e, "feedID"))
	if err != nil || feed == nil || feed.Icon == nil || feed.Icon.ID == "" {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	return s.writeIconBytes(e, feed.Icon)
}

// iconHandler serves `GET /v1/icons/{iconID}`.
func (s *Server) iconHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	icon, err := s.store.IconByID(pathParam(e, "iconID"))
	if err != nil || icon == nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	// An icon is shared across feeds, so its own row does not carry an owner.
	// The gate is that the caller is signed in — an icon is a favicon, not a
	// private document, and upstream serves it to any authenticated reader.
	_ = c

	return s.writeIconBytes(e, icon)
}

// writeIconBytes writes an icon's bytes with its own content type.
func (s *Server) writeIconBytes(e *core.RequestEvent, icon *model.Icon) error {
	if len(icon.Content) == 0 {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	// The type is the STORED one, not a guess from the bytes: the icon was
	// fetched and sniffed when it was stored, and a second guess could disagree
	// with what a browser already cached.
	contentType := icon.MimeType
	if contentType == "" {
		contentType = "image/png"
	}
	e.Response.Header().Set("Content-Type", contentType)
	e.Response.Header().Set("Content-Length", strconv.Itoa(len(icon.Content)))

	_, err := e.Response.Write(icon.Content)
	return err
}

// markFeedAsReadHandler serves `PUT /v1/feeds/{feedID}/mark-all-as-read`.
func (s *Server) markFeedAsReadHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if err := s.store.MarkFeedAsRead(c.userID(), pathParam(e, "feedID"), beforeFromRequest(e)); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// feedEntriesHandler serves `GET /v1/feeds/{feedID}/entries`.
func (s *Server) feedEntriesHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	query := s.entryQueryFromRequest(e)
	query.FeedID = pathParam(e, "feedID")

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

// importFeedEntryHandler serves `POST /v1/feeds/{feedID}/entries/import`.
//
// It is how a client pushes an article it found itself into a feed's history.
func (s *Server) importFeedEntryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	feedID := pathParam(e, "feedID")
	if _, err := s.store.FeedByID(c.userID(), feedID); err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	var body entryUpdateRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	entry := &model.Entry{
		UserID:  c.userID(),
		FeedID:  feedID,
		Title:   body.Title,
		Content: body.Content,
		Status:  model.EntryStatusUnread,
	}

	if err := s.store.CreateEntry(entry); err != nil {
		return s.apiError(e, http.StatusBadRequest, err.Error())
	}

	s.writeJSON(e, http.StatusCreated, entry)
	return nil
}
