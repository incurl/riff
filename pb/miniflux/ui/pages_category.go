package ui

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Creating, renaming and removing categories, and the two pages scoped to one.
//
// # These are the pages the category list links to, and every one of them was
// # missing
//
// `/flux/categories` rendered a list whose "Add category" button, edit pencil,
// remove button and entries/feeds links all pointed at routes that were never
// mounted. An unmounted path under `/flux/` is not a 404 here — the module's own
// `GET /flux/` subtree pattern catches it — so the click landed back on the
// reader and looked like a button that does nothing.

// createCategoryPageHandler renders the new-category form.
func (s *Server) createCategoryPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	view := s.newView(e, user)
	view.Set("menu", "categories")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("form", map[string]any{"Title": "", "HideGlobally": false})

	return view.render("create_category")
}

// createCategoryHandler stores a new category.
func (s *Server) createCategoryHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.renderCategoryFormError(e, user, "create_category", "invalid CSRF token", map[string]any{"Title": ""}, nil)
	}

	title := strings.TrimSpace(e.Request.PostFormValue("title"))
	if title == "" {
		return s.renderCategoryFormError(e, user, "create_category", "The category title is required.", map[string]any{"Title": ""}, nil)
	}

	// A duplicate title is a form error, not a 409: the reader is looking at the
	// form, and the useful answer is the form with a sentence on it.
	exists, err := s.store.AnotherCategoryExists(user.ID, "", title)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	if exists {
		return s.renderCategoryFormError(e, user, "create_category", "This category already exists.", map[string]any{"Title": title}, nil)
	}

	category := &model.Category{UserID: user.ID, Title: title}
	if err := s.store.CreateCategory(category); err != nil {
		return s.renderCategoryFormError(e, user, "create_category", err.Error(), map[string]any{"Title": title}, nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/categories"))
}

// editCategoryPageHandler renders the rename form.
func (s *Server) editCategoryPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	category, err := s.store.Category(user.ID, pathValue(e, "categoryID"))
	if err != nil || category == nil {
		return e.NotFoundError("This category does not exist.", nil)
	}

	return s.renderEditCategory(e, user, category, "")
}

// updateCategoryHandler saves a rename.
func (s *Server) updateCategoryHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	category, err := s.store.Category(user.ID, pathValue(e, "categoryID"))
	if err != nil || category == nil {
		return e.NotFoundError("This category does not exist.", nil)
	}

	if !s.checkFormCSRF(e) {
		return s.renderEditCategory(e, user, category, "invalid CSRF token")
	}

	title := strings.TrimSpace(e.Request.PostFormValue("title"))
	category.HideGlobally = e.Request.PostFormValue("hide_globally") != ""

	if title == "" {
		return s.renderEditCategory(e, user, category, "The category title is required.")
	}

	// The id is passed so renaming to the row's OWN current title is allowed;
	// without it a reader who changed only the checkbox would be refused.
	exists, err := s.store.AnotherCategoryExists(user.ID, category.ID, title)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	if exists {
		return s.renderEditCategory(e, user, category, "This category already exists.")
	}

	category.Title = title
	if err := s.store.UpdateCategory(category); err != nil {
		return s.renderEditCategory(e, user, category, err.Error())
	}

	return e.Redirect(http.StatusFound, s.routePath("/categories"))
}

// removeCategoryHandler deletes a category.
func (s *Server) removeCategoryHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	// The last category cannot go: every feed belongs to one, so removing the
	// only one leaves a subscription with nowhere to be filed. Refused rather
	// than silently re-homing feeds.
	categories, err := s.store.Categories(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	if len(categories) <= 1 {
		return e.Redirect(http.StatusFound, s.routePath("/categories"))
	}

	if !s.checkFormCSRF(e) {
		return e.Redirect(http.StatusFound, s.routePath("/categories"))
	}

	if err := s.store.RemoveCategory(user.ID, pathValue(e, "categoryID")); err != nil {
		return e.NotFoundError("This category does not exist.", nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/categories"))
}

// markCategoryReadHandler marks a category's entries read.
func (s *Server) markCategoryReadHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	if err := s.store.MarkCategoryAsRead(user.ID, pathValue(e, "categoryID"), beforeFromForm(e)); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return s.redirectBack(e, "/categories")
}

// categoryEntriesPageHandler lists one category's entries.
func (s *Server) categoryEntriesPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	category, err := s.store.Category(user.ID, pathValue(e, "categoryID"))
	if err != nil || category == nil {
		return e.NotFoundError("This category does not exist.", nil)
	}

	return s.renderEntryList(e, entryListPage{
		name:  "category_entries",
		route: "/category/" + category.ID + "/entries",
		menu:  "categories",
		query: model.EntryQuery{CategoryID: category.ID, Status: e.Request.URL.Query().Get("status")},
		extra: map[string]any{"category": category},
	})
}

// categoryFeedsPageHandler lists the feeds of one category.
func (s *Server) categoryFeedsPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	category, err := s.store.Category(user.ID, pathValue(e, "categoryID"))
	if err != nil || category == nil {
		return e.NotFoundError("This category does not exist.", nil)
	}

	feeds, err := s.store.Feeds(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	selected := make(model.Feeds, 0, len(feeds))
	for _, feed := range feeds {
		if feed != nil && feed.Category != nil && feed.Category.ID == category.ID {
			selected = append(selected, feed)
		}
	}

	view := s.newView(e, user)
	view.Set("menu", "categories")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("category", category)
	view.Set("feeds", selected)
	view.Set("total", len(selected))

	return view.render("category_feeds")
}

// renderEditCategory renders the rename form, optionally with a message.
func (s *Server) renderEditCategory(e *core.RequestEvent, user *model.User, category *model.Category, message string) error {
	view := s.newView(e, user)
	view.Set("menu", "categories")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("category", category)
	view.Set("form", map[string]any{"Title": category.Title, "HideGlobally": category.HideGlobally})
	if message != "" {
		view.Set("errorMessage", message)
	}

	return view.render("edit_category")
}

// renderCategoryFormError re-renders a category form with a message.
func (s *Server) renderCategoryFormError(e *core.RequestEvent, user *model.User, templateName, message string, form map[string]any, category *model.Category) error {
	view := s.newView(e, user)
	view.Set("menu", "categories")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("form", form)
	view.Set("errorMessage", message)
	if category != nil {
		view.Set("category", category)
	}

	return view.render(templateName)
}

// pathValue returns a route parameter.
func pathValue(e *core.RequestEvent, name string) string {
	return e.Request.PathValue(name)
}

// beforeFromForm reads an optional `before` timestamp from a form or query.
//
// Absent means "everything", which is what a mark-all-as-read button means.
func beforeFromForm(e *core.RequestEvent) time.Time {
	_ = e.Request.ParseForm()
	for _, field := range []string{"before", "before_published"} {
		if raw := strings.TrimSpace(e.Request.FormValue(field)); raw != "" {
			if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
				return time.Unix(seconds, 0).UTC()
			}
		}
	}
	return time.Time{}
}

// checkFormCSRF validates a form's or a script's double-submit token.
//
// # Two spellings, because the page has two kinds of submitter
//
// A plain `<form method="post">` echoes the token as a hidden `csrf` field. The
// page's own JavaScript (`static/js/app.js::sendPOSTRequest`) sends it as an
// `X-Csrf-Token` HEADER instead, which is what every `data-url` action button
// uses. Accepting only the field would make every star/status/remove button
// answer "invalid CSRF token" while the forms worked — so both are read, and the
// same cookie is compared either way.
//
// Returns false on a mismatch; the caller re-renders its form with a message
// rather than answering 403, because the reader is looking at a FORM and an error
// page would lose what they typed.
func (*Server) checkFormCSRF(e *core.RequestEvent) bool {
	if err := e.Request.ParseForm(); err != nil {
		return false
	}

	submitted := e.Request.PostFormValue("csrf")
	if submitted == "" {
		submitted = e.Request.Header.Get("X-Csrf-Token")
	}

	return csrfMatches(e, submitted)
}

// redirectBack returns the reader to where the form was, or to a fallback.
//
// The target is a LOCAL path, and only a local one: a `redirect_url` taken from
// the request would otherwise be an open redirect.
func (s *Server) redirectBack(e *core.RequestEvent, fallback string) error {
	target := fallback
	if candidate := e.Request.FormValue("redirect_url"); candidate != "" && strings.HasPrefix(candidate, "/") {
		target = candidate
	}
	return e.Redirect(http.StatusFound, s.routePath(target))
}

// The actions the category pages post to.
//
// `category_feeds` lists each feed with a remove button and a mark-all-as-read
// button, and `category_entries` offers the starred filter and a refresh. Without
// these the page renders controls that answer with the reader's root handler —
// the module's own subtree pattern, not a 404 — so they look alive.

// categoryFeedRemoveHandler removes one feed from a category page.
func (s *Server) categoryFeedRemoveHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/categories")
	}

	feedID := pathValue(e, "feedID")

	// The feed must belong to the category named in the path, or a hand-built URL
	// could remove a feed by naming any category.
	feed, err := s.store.FeedByID(user.ID, feedID)
	if err != nil || feed == nil || feed.Category == nil || feed.Category.ID != pathValue(e, "categoryID") {
		return e.NotFoundError("This feed does not exist.", nil)
	}

	if err := s.store.RemoveFeed(user.ID, feedID); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return s.redirectBack(e, "/category/"+pathValue(e, "categoryID")+"/feeds")
}

// categoryFeedMarkReadHandler marks one feed's entries read, from a category page.
func (s *Server) categoryFeedMarkReadHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/categories")
	}

	if err := s.store.MarkFeedAsRead(user.ID, pathValue(e, "feedID"), beforeFromForm(e)); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return s.redirectBack(e, "/category/"+pathValue(e, "categoryID")+"/feeds")
}

// categoryRefreshHandler enqueues every feed in a category.
func (s *Server) categoryRefreshHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/categories")
	}

	categoryID := pathValue(e, "categoryID")
	feeds, err := s.store.Feeds(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	for _, feed := range feeds {
		if feed == nil || feed.Category == nil || feed.Category.ID != categoryID {
			continue
		}
		s.enqueueRefresh(user.ID, feed.ID)
	}

	return s.redirectBack(e, "/category/"+categoryID+"/feeds")
}

// categoryStarredPageHandler lists a category's bookmarked entries.
func (s *Server) categoryStarredPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	category, err := s.store.Category(user.ID, pathValue(e, "categoryID"))
	if err != nil || category == nil {
		return e.NotFoundError("This category does not exist.", nil)
	}

	starred := true
	return s.renderEntryList(e, entryListPage{
		name:  "category_entries",
		route: "/category/" + category.ID + "/entries/starred",
		menu:  "categories",
		query: model.EntryQuery{CategoryID: category.ID, Starred: &starred},
		extra: map[string]any{"category": category},
	})
}
