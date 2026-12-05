package ui

import (
	"net/http"
	"strconv"
	"strings"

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

	return s.renderSettings(e, user, "")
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
	readBehaviorNever        = "no_auto_mark_as_read"
	readBehaviorOnView       = "mark_as_read_on_view"
	readBehaviorOnComplete   = "mark_as_read_on_view_but_wait_for_player_completion"
	readBehaviorOnlyOnPlayer = "mark_as_read_only_on_player_completion"
)

// markReadBehaviors returns the select's values, keyed by the stored token.
func markReadBehaviors() map[string]any {
	// FOUR states over TWO booleans, and the fourth is not decoration: the template
	// renders all four radios, so a map with three would give the missing one an
	// EMPTY value and a reader could not select it.
	return map[string]any{
		"NoAutoMarkAsRead":                           readBehaviorNever,
		"MarkAsReadOnView":                           readBehaviorOnView,
		"MarkAsReadOnViewButWaitForPlayerCompletion": readBehaviorOnComplete,
		"MarkAsReadOnlyOnPlayerCompletion":           readBehaviorOnlyOnPlayer,
	}
}

// markReadBehaviorOf derives the select's current value from the two booleans.
func markReadBehaviorOf(user *model.User) string {
	switch {
	case user.MarkReadOnView && user.MarkReadOnMediaPlayerCompletion:
		return readBehaviorOnComplete
	case user.MarkReadOnView:
		return readBehaviorOnView
	case user.MarkReadOnMediaPlayerCompletion:
		return readBehaviorOnlyOnPlayer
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

	return s.renderSubscribe(e, user, nil, "")
}

// subscribeSubmit creates a feed from the form.
//
// Validation and the actual fetch are the CATEGORY/title minimum here: the feed
// is created with the settings the form carries and the first poll fills it in.
// A form that fetched synchronously would block the request on a slow site.
// subscriptionForm is the add-a-feed form's values.
//
// Every key the template reads is present even when it is empty: an unset map key
// renders as `<no value>` in a `value=` attribute, which the reader then sees in
// the field.
func subscriptionForm(request *model.FeedCreationRequest) map[string]any {
	if request == nil {
		request = &model.FeedCreationRequest{}
	}

	return map[string]any{
		"URL":                         request.FeedURL,
		"CategoryID":                  request.CategoryID,
		"UserAgent":                   request.UserAgent,
		"Cookie":                      request.Cookie,
		"Username":                    request.Username,
		"Password":                    request.Password,
		"Crawler":                     request.Crawler,
		"IgnoreEntryUpdates":          request.IgnoreEntryUpdates,
		"Disabled":                    request.Disabled,
		"NoMediaPlayer":               request.NoMediaPlayer,
		"IgnoreHTTPCache":             request.IgnoreHTTPCache,
		"AllowSelfSignedCertificates": request.AllowSelfSignedCertificates,
		"FetchViaProxy":               request.FetchViaProxy,
		"HideGlobally":                request.HideGlobally,
		"DisableHTTP2":                request.DisableHTTP2,
		"ScraperRules":                request.ScraperRules,
		"RewriteRules":                request.RewriteRules,
		"UrlRewriteRules":             request.URLRewriteRules,
		"BlocklistRules":              request.BlocklistRules,
		"KeeplistRules":               request.KeeplistRules,
		"BlockFilterEntryRules":       request.BlockFilterEntryRules,
		"KeepFilterEntryRules":        request.KeepFilterEntryRules,
		"ProxyURL":                    request.ProxyURL,
	}
}

// subscriptionRequestFromForm reads the add-a-feed form into a create request.
//
// The field names are the TEMPLATE's, which are upstream's — and two of them are
// not the model's spellings, which is what broke this form: the category is
// `category_id` (the handler used to read `category`, so it always looked empty
// and every submit answered "a feed URL and a category are required"), and the
// feed URL is `url`.
func subscriptionRequestFromForm(e *core.RequestEvent) *model.FeedCreationRequest {
	form := e.Request.PostForm

	// Checkboxes: absent means unchecked, which is the browser's contract.
	checked := func(name string) bool { return form.Get(name) != "" }

	return &model.FeedCreationRequest{
		FeedURL:                     strings.TrimSpace(form.Get("url")),
		CategoryID:                  strings.TrimSpace(form.Get("category_id")),
		UserAgent:                   form.Get("user_agent"),
		Cookie:                      form.Get("cookie"),
		Username:                    form.Get("feed_username"),
		Password:                    form.Get("feed_password"),
		Crawler:                     checked("crawler"),
		IgnoreEntryUpdates:          checked("ignore_entry_updates"),
		Disabled:                    checked("disabled"),
		NoMediaPlayer:               checked("no_media_player"),
		IgnoreHTTPCache:             checked("ignore_http_cache"),
		AllowSelfSignedCertificates: checked("allow_self_signed_certificates"),
		FetchViaProxy:               checked("fetch_via_proxy"),
		HideGlobally:                checked("hide_globally"),
		DisableHTTP2:                checked("disable_http2"),
		ScraperRules:                form.Get("scraper_rules"),
		RewriteRules:                form.Get("rewrite_rules"),
		URLRewriteRules:             form.Get("urlrewrite_rules"),
		BlocklistRules:              form.Get("blocklist_rules"),
		KeeplistRules:               form.Get("keeplist_rules"),
		BlockFilterEntryRules:       form.Get("block_filter_entry_rules"),
		KeepFilterEntryRules:        form.Get("keep_filter_entry_rules"),
		ProxyURL:                    form.Get("proxy_url"),
	}
}

// renderSubscribe renders the add-a-feed form with a message.
func (s *Server) renderSubscribe(e *core.RequestEvent, user *model.User, request *model.FeedCreationRequest, message string) error {
	categories, err := s.store.Categories(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	view := s.newView(e, user)
	view.Set("menu", "feeds")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("categories", categories)
	view.Set("defaultUserAgent", s.opts.DefaultUserAgent)
	view.Set("form", subscriptionForm(request))
	if message != "" {
		view.Set("errorMessage", message)
	}

	return view.render("add_subscription")
}

// subscribeSubmit creates a feed from the form.
//
// # The feed is really FETCHED, not just inserted
//
// The obvious implementation inserts a row with the URL the reader typed. That
// accepts a URL that is not a feed at all — the reader gets a subscription that
// never produces an article and no message saying why — and it throws away every
// per-feed option the form offers. So this goes through the ported
// `handler.CreateFeed`, which fetches the URL, parses it, and fails with the
// reason when it cannot.
func (s *Server) subscribeSubmit(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.renderSubscribe(e, user, nil, "invalid CSRF token")
	}

	request := subscriptionRequestFromForm(e)

	if request.FeedURL == "" {
		return s.renderSubscribe(e, user, request, "The feed URL is required.")
	}
	if request.CategoryID == "" {
		return s.renderSubscribe(e, user, request, "A category is required.")
	}

	if s.opts.FeedCreator == nil {
		// A bare test app mounts the UI without a fetcher. Said plainly rather
		// than pretending to have subscribed.
		return s.renderSubscribe(e, user, request, "Subscription is not available on this instance.")
	}

	if err := s.opts.FeedCreator.CreateFeed(user.ID, request); err != nil {
		return s.renderSubscribe(e, user, request, err.Error())
	}

	return e.Redirect(http.StatusFound, s.routePath("/feeds"))
}

// settingsSubmit saves the reader's preferences.
//
// # This handler did not exist
//
// The settings page rendered a form that posted to `/settings`, and only `GET
// /settings` was mounted. So the submit fell through to the module's root handler,
// answered a 302, and every preference — the theme most visibly — reverted on the
// next page load. Nothing errored, which is why it read as "settings do not
// persist" rather than as a missing route.
func (s *Server) settingsSubmit(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.renderSettings(e, user, "invalid CSRF token")
	}

	form := e.Request.PostForm

	// Text values are taken as sent; an empty one is a real choice ("no custom CSS").
	user.Theme = strings.TrimSpace(form.Get("theme"))
	user.Language = strings.TrimSpace(form.Get("language"))
	user.Timezone = strings.TrimSpace(form.Get("timezone"))
	user.EntryDirection = strings.TrimSpace(form.Get("entry_direction"))
	user.EntryOrder = strings.TrimSpace(form.Get("entry_order"))
	user.DisplayMode = strings.TrimSpace(form.Get("display_mode"))
	user.GestureNav = strings.TrimSpace(form.Get("gesture_nav"))
	user.DefaultHomePage = strings.TrimSpace(form.Get("default_home_page"))
	user.CategoriesSortingOrder = strings.TrimSpace(form.Get("categories_sorting_order"))
	user.Stylesheet = form.Get("custom_css")
	user.CustomJS = form.Get("custom_js")
	user.ExternalFontHosts = strings.TrimSpace(form.Get("external_font_hosts"))
	user.BlockFilterEntryRules = form.Get("block_filter_entry_rules")
	user.KeepFilterEntryRules = form.Get("keep_filter_entry_rules")

	// Checkboxes: absent means unchecked, which is the browser's contract.
	user.KeyboardShortcuts = form.Get("keyboard_shortcuts") != ""
	user.ShowReadingTime = form.Get("show_reading_time") != ""
	user.EntrySwipe = form.Get("entry_swipe") != ""
	user.AlwaysOpenExternalLinks = form.Get("always_open_external_links") != ""
	user.OpenExternalLinksInNewTab = form.Get("open_external_links_in_new_tab") != ""

	// The three-state radio is TWO booleans, so it is decoded in one place rather
	// than at each of the four options.
	switch form.Get("mark_read_behavior") {
	case readBehaviorOnView:
		user.MarkReadOnView, user.MarkReadOnMediaPlayerCompletion = true, false
	case readBehaviorOnComplete:
		user.MarkReadOnView, user.MarkReadOnMediaPlayerCompletion = true, true
	case readBehaviorOnlyOnPlayer:
		user.MarkReadOnView, user.MarkReadOnMediaPlayerCompletion = false, true
	default:
		user.MarkReadOnView, user.MarkReadOnMediaPlayerCompletion = false, false
	}

	// Numbers fall back to the stored value rather than to zero: a field the browser
	// sent empty (or a typo) must not wipe a setting, and zero is a meaningful value
	// for none of these.
	if value, err := strconv.Atoi(strings.TrimSpace(form.Get("entries_per_page"))); err == nil {
		if value < 1 {
			value = 1
		}
		if value > maxEntriesPerPage {
			value = maxEntriesPerPage
		}
		user.EntriesPerPage = value
	}
	if value, err := strconv.Atoi(strings.TrimSpace(form.Get("default_reading_speed"))); err == nil && value > 0 {
		user.DefaultReadingSpeed = value
	}
	if value, err := strconv.Atoi(strings.TrimSpace(form.Get("cjk_reading_speed"))); err == nil && value > 0 {
		user.CJKReadingSpeed = value
	}
	if value, err := strconv.ParseFloat(strings.TrimSpace(form.Get("media_playback_rate")), 64); err == nil && value > 0 {
		user.MediaPlaybackRate = value
	}

	if err := s.store.UpdateUserPreferences(user); err != nil {
		return s.renderSettings(e, user, err.Error())
	}

	return e.Redirect(http.StatusFound, s.routePath("/settings"))
}

// renderSettings renders the settings page, optionally with a message.
func (s *Server) renderSettings(e *core.RequestEvent, user *model.User, message string) error {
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
	if message != "" {
		view.Set("errorMessage", message)
	}

	return view.render("settings")
}
