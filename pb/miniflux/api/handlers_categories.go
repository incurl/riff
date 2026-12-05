package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The category endpoints.

// categoriesResponse is upstream's listing envelope.
type categoriesResponse struct {
	Total      int              `json:"total"`
	Categories model.Categories `json:"categories"`
}

// categoryRequest is the create/update body.
type categoryRequest struct {
	Title        string `json:"title"`
	HideGlobally bool   `json:"hide_globals"`
}

// listCategoriesHandler serves `GET /v1/categories`.
//
// `counts=true` asks for the per-category feed and unread tallies. They are
// pointers on the model so an ABSENT counter stays absent rather than reading as
// zero — which is what tells a client "nobody asked" from "nothing there".
func (s *Server) listCategoriesHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	categories, err := s.store.Categories(c.userID())
	if err != nil {
		return s.storeError(e, err)
	}

	if queryBool(e, "counts", false) {
		feeds, feedErr := s.store.Feeds(c.userID())
		if feedErr != nil {
			return s.storeError(e, feedErr)
		}
		attachCategoryCounts(categories, feeds)
	}

	s.writeJSON(e, http.StatusOK, categoriesResponse{Total: len(categories), Categories: categories})
	return nil
}

// attachCategoryCounts fills the per-category tallies in one pass.
//
// One pass, not one per category: the feed list is already in memory, and a
// query per category is an N+1 on a page that drew a list.
func attachCategoryCounts(categories model.Categories, feeds model.Feeds) {
	feedCounts := make(map[string]int, len(categories))
	unreadCounts := make(map[string]int, len(categories))

	for _, feed := range feeds {
		if feed == nil || feed.Category == nil {
			continue
		}
		feedCounts[feed.Category.ID]++
		unreadCounts[feed.Category.ID] += feed.UnreadCount
	}

	// model.Categories is a slice of VALUES, so the counters are set through an
	// index: ranging by value would fill a copy and the response would carry no
	// counts at all.
	for index := range categories {
		category := &categories[index]
		feedCount := feedCounts[category.ID]
		unread := unreadCounts[category.ID]
		category.FeedCount = &feedCount
		category.TotalUnread = &unread
	}
}

// createCategoryHandler serves `POST /v1/categories`.
func (s *Server) createCategoryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	var body categoryRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	title := strings.TrimSpace(body.Title)
	if title == "" {
		return s.apiError(e, http.StatusBadRequest, "category title is required")
	}

	// A duplicate title is a 409, not a second category with the same name: a
	// client that retries a create must not end up with two.
	exists, err := s.store.AnotherCategoryExists(c.userID(), "", title)
	if err != nil {
		return s.storeError(e, err)
	}
	if exists {
		return s.apiError(e, http.StatusConflict, "this category already exists")
	}

	category := &model.Category{UserID: c.userID(), Title: title, HideGlobally: body.HideGlobally}
	if err := s.store.CreateCategory(category); err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusCreated, category)
	return nil
}

// updateCategoryHandler serves `PUT /v1/categories/{categoryID}`.
func (s *Server) updateCategoryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	category, err := s.store.Category(c.userID(), pathParam(e, "categoryID"))
	if err != nil || category == nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	var body categoryRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	title := strings.TrimSpace(body.Title)
	if title == "" {
		return s.apiError(e, http.StatusBadRequest, "category title is required")
	}

	exists, err := s.store.AnotherCategoryExists(c.userID(), category.ID, title)
	if err != nil {
		return s.storeError(e, err)
	}
	if exists {
		return s.apiError(e, http.StatusConflict, "this category already exists")
	}

	category.Title = title
	category.HideGlobally = body.HideGlobally
	if err := s.store.UpdateCategory(category); err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusCreated, category)
	return nil
}

// removeCategoryHandler serves `DELETE /v1/categories/{categoryID}`.
func (s *Server) removeCategoryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	categories, err := s.store.Categories(c.userID())
	if err != nil {
		return s.storeError(e, err)
	}

	categoryID := pathParam(e, "categoryID")

	// The LAST category cannot be deleted, which is upstream's rule: every feed
	// must belong to one, so removing the only one would leave a subscription
	// with nowhere to be filed.
	if len(categories) <= 1 {
		return s.apiError(e, http.StatusBadRequest, "this category cannot be removed because it is the only one")
	}

	if err := s.store.RemoveCategory(c.userID(), categoryID); err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// markCategoryAsReadHandler serves `PUT /v1/categories/{categoryID}/mark-all-as-read`.
func (s *Server) markCategoryAsReadHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if err := s.store.MarkCategoryAsRead(c.userID(), pathParam(e, "categoryID"), beforeFromRequest(e)); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// categoryFeedsHandler serves `GET /v1/categories/{categoryID}/feeds`.
func (s *Server) categoryFeedsHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	feeds, err := s.store.Feeds(c.userID())
	if err != nil {
		return s.storeError(e, err)
	}

	categoryID := pathParam(e, "categoryID")
	selected := make(model.Feeds, 0, len(feeds))
	for _, feed := range feeds {
		if feed != nil && feed.Category != nil && feed.Category.ID == categoryID {
			selected = append(selected, feed)
		}
	}

	s.writeJSON(e, http.StatusOK, feedsResponse{Total: len(selected), Feeds: selected})
	return nil
}

// refreshCategoryHandler serves `PUT /v1/categories/{categoryID}/refresh`.
func (s *Server) refreshCategoryHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if s.opts.Refresher == nil {
		return s.apiError(e, http.StatusServiceUnavailable, "the background scheduler is not running")
	}

	feeds, err := s.store.Feeds(c.userID())
	if err != nil {
		return s.storeError(e, err)
	}

	categoryID := pathParam(e, "categoryID")
	for _, feed := range feeds {
		if feed == nil || feed.Category == nil || feed.Category.ID != categoryID {
			continue
		}
		if refreshErr := s.opts.Refresher.RefreshFeed(c.userID(), feed.ID); refreshErr != nil {
			return s.apiError(e, http.StatusInternalServerError, "could not queue the refresh")
		}
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// categoryEntriesHandler serves `GET /v1/categories/{categoryID}/entries`.
func (s *Server) categoryEntriesHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	query := s.entryQueryFromRequest(e)
	query.CategoryID = pathParam(e, "categoryID")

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

// beforeFromRequest reads the `before` timestamp a mark-as-read call carries.
//
// A `before` in the past marks only what is older; its ABSENCE marks everything,
// which is what a client that sends no timestamp means.
func beforeFromRequest(e *core.RequestEvent) time.Time {
	if value, ok := queryTime(e, "before"); ok {
		return value
	}
	if value, ok := queryTime(e, "before_published"); ok {
		return value
	}
	return time.Time{}
}
