package ui

import (
	"net/http"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The management pages the sidebar links to: the feed list, the category list,
// the subscription form and the reader's settings.
//
// These are what make the navigation whole. A sidebar link to a route this module
// does not mount falls through to the SPA catch-all and shows an unrelated
// application — which reads as a broken UI rather than as a missing feature.

// maxEntriesPerPage bounds the reader's page-size preference.
//
// It is the model's own entry limit, so the form's `max` attribute and the query
// the list pages run cannot disagree.
const maxEntriesPerPage = model.MaxEntryLimit

// feedsHandler renders the subscription list.
func (s *Server) feedsHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	feeds, err := s.store.Feeds(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	// The page counts the feeds that have ever failed, which is the sidebar's
	// error badge — it is the same number /status reports.
	withErrors := 0
	for _, feed := range feeds {
		if feed.ParsingErrorCount > 0 {
			withErrors++
		}
	}

	view := s.newView(e, user)
	view.Set("menu", "feeds")
	view.Set("feeds", feeds)
	view.Set("countErrorFeeds", withErrors)
	view.Set("countUnread", countUnread(s, user.ID))

	return view.render("feeds")
}

// categoriesHandler renders the category list.
func (s *Server) categoriesHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	categories, err := s.store.Categories(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	feeds, err := s.store.Feeds(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	// The page shows a feed count and an unread count per category, so the
	// grouping is done here rather than in the template: a template that walked
	// the feed list per category would be quadratic in the number of categories.
	counts := make(map[string]*categoryCounts, len(categories))
	for index := range categories {
		counts[categories[index].ID] = &categoryCounts{Category: &categories[index]}
	}
	for _, feed := range feeds {
		if feed == nil || feed.Category == nil {
			continue
		}
		entry, ok := counts[feed.Category.ID]
		if !ok {
			continue
		}
		entry.FeedCount++
		entry.UnreadCount += feed.UnreadCount
	}

	// The template renders the counts OFF THE CATEGORY (`deRef .TotalUnread`), not
	// off the `counts` map, so the same numbers are written back onto the rows. The
	// map stays because the per-feed grouping above is keyed by it.
	for index := range categories {
		if entry, ok := counts[categories[index].ID]; ok {
			feedCount := entry.FeedCount
			unread := entry.UnreadCount
			categories[index].FeedCount = &feedCount
			categories[index].TotalUnread = &unread
		}
	}

	view := s.newView(e, user)
	view.Set("menu", "categories")
	view.Set("categories", categories)
	view.Set("counts", counts)
	// The header total is the CATEGORY count: this page lists categories.
	view.Set("total", len(categories))
	view.Set("countUnread", countUnread(s, user.ID))

	return view.render("categories")
}

// categoryCounts is one category's tallies on the category page.
type categoryCounts struct {
	Category    *model.Category
	FeedCount   int
	UnreadCount int
}

// settingsHandler renders the reader's settings.
func (s *Server) settingsHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	view := s.newView(e, user)
	view.Set("menu", "settings")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("form", settingsFormOf(user))
	view.Set("themes", model.Themes())
	view.Set("languages", availableLanguages())
	view.Set("timezones", commonTimezones())
	view.Set("default_home_pages", defaultHomePages())
	view.Set("categories_sorting_options", categoriesSortingOptions())
	view.Set("maxEntriesPerPage", maxEntriesPerPage)
	view.Set("readBehaviors", markReadBehaviors())

	return view.render("settings")
}

// settingsFormOf projects a reader's preferences onto the form's field names.
//
// The form names are the template's, which are upstream's, so they are a
// different spelling from the model's in places (`custom_css` for the
// stylesheet). The projection lives here rather than in the model so the stored
// shape stays the module's own.
func settingsFormOf(user *model.User) map[string]any {
	return map[string]any{
		"Theme":                     user.Theme,
		"Language":                  user.Language,
		"Timezone":                  user.Timezone,
		"EntryDirection":            user.EntryDirection,
		"EntryOrder":                user.EntryOrder,
		"EntriesPerPage":            user.EntriesPerPage,
		"KeyboardShortcuts":         user.KeyboardShortcuts,
		"ShowReadingTime":           user.ShowReadingTime,
		"CustomCSS":                 user.Stylesheet,
		"CustomJS":                  user.CustomJS,
		"ExternalFontHosts":         user.ExternalFontHosts,
		"EntrySwipe":                user.EntrySwipe,
		"GestureNav":                user.GestureNav,
		"DisplayMode":               user.DisplayMode,
		"DefaultReadingSpeed":       user.DefaultReadingSpeed,
		"CJKReadingSpeed":           user.CJKReadingSpeed,
		"DefaultHomePage":           user.DefaultHomePage,
		"CategoriesSortingOrder":    user.CategoriesSortingOrder,
		"MarkReadBehavior":          markReadBehaviorOf(user),
		"MediaPlaybackRate":         user.MediaPlaybackRate,
		"BlockFilterEntryRules":     user.BlockFilterEntryRules,
		"KeepFilterEntryRules":      user.KeepFilterEntryRules,
		"AlwaysOpenExternalLinks":   user.AlwaysOpenExternalLinks,
		"OpenExternalLinksInNewTab": user.OpenExternalLinksInNewTab,
	}
}

// The three mark-as-read behaviours the settings page offers.
//
// They are a SELECT of three states over TWO stored booleans, which is why the
// projection is a function rather than a field copy.
const (
	readBehaviorNever      = "no_auto_mark_as_read"
	readBehaviorOnView     = "mark_as_read_on_view"
	readBehaviorOnComplete = "mark_as_read_on_view_but_wait_for_player_completion"
)

// markReadBehaviors returns the select's values, keyed by the stored token.
func markReadBehaviors() map[string]any {
	return map[string]any{
		"NoAutoMarkAsRead":                           readBehaviorNever,
		"MarkAsReadOnView":                           readBehaviorOnView,
		"MarkAsReadOnViewButWaitForPlayerCompletion": readBehaviorOnComplete,
	}
}

// markReadBehaviorOf derives the select's current value from the two booleans.
func markReadBehaviorOf(user *model.User) string {
	switch {
	case user.MarkReadOnView && user.MarkReadOnMediaPlayerCompletion:
		return readBehaviorOnComplete
	case user.MarkReadOnView:
		return readBehaviorOnView
	default:
		return readBehaviorNever
	}
}

// availableLanguages returns the translation catalogues this port ships.
//
// It is the locale package's own list, so a language appears in the selector
// exactly when a catalogue exists for it — a selector offering a language with no
// catalogue would render every label as its raw key.
func availableLanguages() map[string]string {
	return localeAvailable()
}

// defaultHomePages returns the pages a reader may choose as their front page.
//
// These are the READING pages, because those are the ones this port mounts: a
// choice pointing at an unmounted route would be a setting that lands the reader
// on the SPA.
func defaultHomePages() map[string]string {
	return map[string]string{
		"unread":  "Unread",
		"history": "History",
		"starred": "Starred",
	}
}

// categoriesSortingOptions returns the sidebar's ordering choices.
func categoriesSortingOptions() map[string]string {
	return map[string]string{
		"alphabetically": "Alphabetically",
		"unread_count":   "Unread count",
	}
}

// commonTimezones returns the timezone choices the settings page offers.
//
// A curated list rather than the system's: the template renders every entry as an
// <option>, and the full IANA database is ~600 entries on a page that already has
// a form on it.
func commonTimezones() []string {
	return []string{
		"UTC",
		"Africa/Cairo", "Africa/Johannesburg", "Africa/Lagos",
		"America/Chicago", "America/Denver", "America/Los_Angeles",
		"America/New_York", "America/Sao_Paulo", "America/Toronto",
		"Asia/Dubai", "Asia/Hong_Kong", "Asia/Kolkata", "Asia/Seoul",
		"Asia/Shanghai", "Asia/Singapore", "Asia/Tokyo",
		"Australia/Perth", "Australia/Sydney",
		"Europe/Berlin", "Europe/London", "Europe/Madrid", "Europe/Moscow",
		"Europe/Paris", "Europe/Rome", "Europe/Warsaw",
		"Pacific/Auckland",
	}
}

// subscribeHandler renders the add-a-feed form.
func (s *Server) subscribeHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	categories, err := s.store.Categories(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	view := s.newView(e, user)
	view.Set("menu", "feeds")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("categories", categories)
	view.Set("defaultUserAgent", s.opts.DefaultUserAgent)
	view.Set("form", map[string]any{})

	return view.render("add_subscription")
}

// subscribeSubmit creates a feed from the form.
//
// Validation and the actual fetch are the CATEGORY/title minimum here: the feed
// is created with the settings the form carries and the first poll fills it in.
// A form that fetched synchronously would block the request on a slow site.
func (s *Server) subscribeSubmit(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	if err := e.Request.ParseForm(); err != nil {
		return e.BadRequestError("invalid form", nil)
	}

	feedURL := e.Request.PostFormValue("url")
	categoryID := e.Request.PostFormValue("category")
	if feedURL == "" || categoryID == "" {
		return e.BadRequestError("a feed URL and a category are required", nil)
	}

	feed := &model.Feed{
		UserID:   user.ID,
		FeedURL:  feedURL,
		Title:    e.Request.PostFormValue("title"),
		Category: &model.Category{ID: categoryID},
	}
	if err := s.store.CreateFeed(feed); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/feeds"))
}
