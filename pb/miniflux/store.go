package miniflux

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The physical collection names.
//
// Every collection this module owns carries the `miniflux_` prefix, for the
// same reason the forum's carry `forum_`: the module owns its tables, and a
// prefix keeps a rename from colliding with a host collection. PocketBase's
// collection-name rule is `^\w+$`, so the prefix must not contain a hyphen.
//
// They are constants rather than literals because a typo in a collection name
// is not a compile error — it is a runtime "collection not found" that only
// appears on the code path that uses it.
const (
	collectionCategories = "miniflux_categories"
	collectionIcons      = "miniflux_icons"
	collectionFeeds      = "miniflux_feeds"
	collectionEntries    = "miniflux_entries"
	collectionTombstones = "miniflux_entry_tombstones"
	collectionUserPrefs  = "miniflux_user_prefs"
)

// The column names that are NOT upstream's.
//
// Upstream's `fetch_via_proxy` is stored as `use_proxy` because PocketBase
// reserves the substring `_via_` in a field name (a back-relation is named
// `<collection>_via_<field>`). See the migration for the full reasoning. The
// conversion functions below are the ONLY place that knows this, so a caller
// reads `feed.FetchViaProxy` and never the column name.
const (
	fieldUseProxy = "use_proxy"
	// fieldRefreshInterval is the per-feed polling override the port adds.
	fieldRefreshInterval = "refresh_interval"
)

// ErrNotFound is returned when a row does not exist, or exists but belongs to
// another user.
//
// The two cases are deliberately indistinguishable: a caller that could tell
// "no such feed" from "not your feed" would be an existence oracle for other
// users' feed ids.
var ErrNotFound = errors.New("miniflux: not found")

// ErrEntryTombstoned is returned when a refresh tries to recreate an entry
// the reader deleted.
//
// It is not a failure — the refresh carries on and the entry is simply not
// created — but it is distinguished so the caller can tell "skipped on
// purpose" from "written".
var ErrEntryTombstoned = errors.New("miniflux: the entry was deleted by the reader")

// ---------------------------------------------------------------------------
// Feed
// ---------------------------------------------------------------------------

// recordToFeed converts a `miniflux_feeds` row into a model.Feed.
//
// The category and the icon are NOT resolved here: doing so would be an N+1
// on every feed in a listing. The listing queries resolve them in one batch
// and attach them; a single-feed read resolves them directly.
func recordToFeed(record *core.Record) *model.Feed {
	feed := &model.Feed{
		ID:          record.Id,
		UserID:      record.GetString("user"),
		FeedURL:     record.GetString("feed_url"),
		SiteURL:     record.GetString("site_url"),
		Title:       record.GetString("title"),
		Description: record.GetString("description"),
		Language:    record.GetString("language"),

		CheckedAt:   record.GetDateTime("checked_at").Time(),
		NextCheckAt: record.GetDateTime("next_check_at").Time(),

		EtagHeader:         record.GetString("etag_header"),
		LastModifiedHeader: record.GetString("last_modified_header"),

		ParsingErrorMsg:   record.GetString("parsing_error_msg"),
		ParsingErrorCount: record.GetInt("parsing_error_count"),

		ScraperRules:          record.GetString("scraper_rules"),
		RewriteRules:          record.GetString("rewrite_rules"),
		BlocklistRules:        record.GetString("blocklist_rules"),
		KeeplistRules:         record.GetString("keeplist_rules"),
		BlockFilterEntryRules: record.GetString("block_filter_entry_rules"),
		KeepFilterEntryRules:  record.GetString("keep_filter_entry_rules"),
		URLRewriteRules:       record.GetString("urlrewrite_rules"),

		UserAgent: record.GetString("user_agent"),
		Cookie:    record.GetString("cookie"),
		Username:  record.GetString("username"),
		Password:  record.GetString("password"),
		ProxyURL:  record.GetString("proxy_url"),

		Disabled:                    record.GetBool("disabled"),
		NoMediaPlayer:               record.GetBool("no_media_player"),
		IgnoreHTTPCache:             record.GetBool("ignore_http_cache"),
		AllowSelfSignedCertificates: record.GetBool("allow_self_signed_certificates"),
		FetchViaProxy:               record.GetBool(fieldUseProxy),
		HideGlobally:                record.GetBool("hide_globally"),
		DisableHTTP2:                record.GetBool("disable_http2"),
		Crawler:                     record.GetBool("crawler"),
		IgnoreEntryUpdates:          record.GetBool("ignore_entry_updates"),

		RefreshInterval: record.GetInt(fieldRefreshInterval),
	}

	if categoryID := record.GetString("category"); categoryID != "" {
		feed.Category = &model.Category{ID: categoryID}
	}

	// The icon is ALWAYS non-nil, which is upstream's invariant and not an
	// accident: its `entry.html` reads `{{ if ne .entry.Feed.Icon.IconID 0 }}`
	// with no nil guard, so a nil Icon is a template error that takes the whole
	// ENTRY page down — the page a reader opens for every article. An empty value
	// means "this feed has no icon", and `IconID` is the 0 that test wants.
	feed.Icon = &model.Icon{}
	if iconID := record.GetString("icon"); iconID != "" {
		feed.Icon = &model.Icon{ID: iconID}
	}

	return feed
}

// applyFeedToRecord writes a model.Feed onto a `miniflux_feeds` row.
//
// The category is written only when the model carries one: a listing that
// resolved the category for display must not write it back, and a feed whose
// Category is nil is one the caller never set.
func applyFeedToRecord(record *core.Record, feed *model.Feed) {
	record.Set("user", feed.UserID)
	record.Set("feed_url", feed.FeedURL)
	record.Set("site_url", feed.SiteURL)
	record.Set("title", feed.Title)
	record.Set("description", feed.Description)
	record.Set("language", feed.Language)

	record.Set("checked_at", dateTimeOrZero(feed.CheckedAt))
	record.Set("next_check_at", dateTimeOrZero(feed.NextCheckAt))

	record.Set("etag_header", feed.EtagHeader)
	record.Set("last_modified_header", feed.LastModifiedHeader)

	record.Set("parsing_error_msg", feed.ParsingErrorMsg)
	record.Set("parsing_error_count", feed.ParsingErrorCount)

	record.Set("scraper_rules", feed.ScraperRules)
	record.Set("rewrite_rules", feed.RewriteRules)
	record.Set("blocklist_rules", feed.BlocklistRules)
	record.Set("keeplist_rules", feed.KeeplistRules)
	record.Set("block_filter_entry_rules", feed.BlockFilterEntryRules)
	record.Set("keep_filter_entry_rules", feed.KeepFilterEntryRules)
	record.Set("urlrewrite_rules", feed.URLRewriteRules)

	record.Set("user_agent", feed.UserAgent)
	record.Set("cookie", feed.Cookie)
	record.Set("username", feed.Username)
	record.Set("password", feed.Password)
	record.Set("proxy_url", feed.ProxyURL)

	record.Set("disabled", feed.Disabled)
	record.Set("no_media_player", feed.NoMediaPlayer)
	record.Set("ignore_http_cache", feed.IgnoreHTTPCache)
	record.Set("allow_self_signed_certificates", feed.AllowSelfSignedCertificates)
	record.Set(fieldUseProxy, feed.FetchViaProxy)
	record.Set("hide_globally", feed.HideGlobally)
	record.Set("disable_http2", feed.DisableHTTP2)
	record.Set("crawler", feed.Crawler)
	record.Set("ignore_entry_updates", feed.IgnoreEntryUpdates)

	record.Set(fieldRefreshInterval, feed.RefreshInterval)

	if feed.Category != nil && feed.Category.ID != "" {
		record.Set("category", feed.Category.ID)
	}
	if feed.Icon != nil && feed.Icon.ID != "" {
		record.Set("icon", feed.Icon.ID)
	}
}

// ---------------------------------------------------------------------------
// Entry
// ---------------------------------------------------------------------------

// recordToEntry converts a `miniflux_entries` row into a model.Entry.
func recordToEntry(record *core.Record) *model.Entry {
	entry := &model.Entry{
		ID:          record.Id,
		UserID:      record.GetString("user"),
		FeedID:      record.GetString("feed"),
		Status:      record.GetString("status"),
		Hash:        record.GetString("hash"),
		Title:       record.GetString("title"),
		URL:         record.GetString("url"),
		CommentsURL: record.GetString("comments_url"),
		Language:    record.GetString("language"),
		Date:        record.GetDateTime("published_at").Time(),
		CreatedAt:   record.GetDateTime("created").Time(),
		ChangedAt:   record.GetDateTime("changed_at").Time(),
		Content:     record.GetString("content"),
		Author:      record.GetString("author"),
		ShareCode:   record.GetString("share_code"),
		Starred:     record.GetBool("starred"),
		ReadingTime: record.GetInt("reading_time"),
	}

	entry.Tags = decodeStringList(record, "tags")
	entry.Enclosures = decodeEnclosures(record, "enclosures", entry.ID, entry.UserID)

	return entry
}

// applyEntryToRecord writes a model.Entry onto a `miniflux_entries` row.
//
// The enclosures are written with synthesised ids so a later read returns the
// same identifiers a progression save addressed.
func applyEntryToRecord(record *core.Record, entry *model.Entry) {
	record.Set("user", entry.UserID)
	record.Set("feed", entry.FeedID)
	record.Set("hash", entry.Hash)
	// The status is NORMALISED on the way in, not just on the way out.
	//
	// A parser does not set a status: an entry it produces is, by definition, one the
	// reader has not opened. Writing `entry.Status` raw therefore wrote an EMPTY
	// string into a required select field, and every entry from a parsed feed failed
	// validation with "status: cannot be blank" — which is what made a fresh
	// subscription show zero articles while the feed row itself saved fine.
	record.Set("status", entryStatus(entry.Status))
	record.Set("starred", entry.Starred)
	record.Set("title", entry.Title)
	record.Set("url", entry.URL)
	record.Set("comments_url", entry.CommentsURL)
	record.Set("author", entry.Author)
	record.Set("language", entry.Language)
	record.Set("share_code", entry.ShareCode)
	record.Set("content", entry.Content)
	record.Set("published_at", dateTimeOrZero(entry.Date))
	record.Set("changed_at", dateTimeOrZero(entry.ChangedAt))
	record.Set("reading_time", entry.ReadingTime)

	tags := entry.Tags
	if tags == nil {
		tags = []string{}
	}
	record.Set("tags", tags)

	record.Set("enclosures", encodeEnclosures(entry.Enclosures, entry.ID, entry.UserID))
}

// decodeStringList reads a JSON string array column.
//
// A JSON column arrives as `types.JSONRaw` (raw bytes) or as a decoded
// `[]any`, depending on whether the row came from a query or a fresh write, so
// every shape the column can take is accepted. A column that holds something
// else is an empty list rather than an error: a malformed tag list must not
// stop an entry from rendering.
func decodeStringList(record *core.Record, field string) []string {
	raw := record.Get(field)
	if raw == nil {
		return []string{}
	}

	switch value := raw.(type) {
	case types.JSONRaw:
		var list []string
		if err := json.Unmarshal(value, &list); err != nil {
			return []string{}
		}
		if list == nil {
			return []string{}
		}
		return list
	case []byte:
		var list []string
		if err := json.Unmarshal(value, &list); err != nil {
			return []string{}
		}
		if list == nil {
			return []string{}
		}
		return list
	case []string:
		if value == nil {
			return []string{}
		}
		return value
	case []any:
		list := make([]string, 0, len(value))
		for _, item := range value {
			if text, ok := item.(string); ok {
				list = append(list, text)
			}
		}
		return list
	default:
		return []string{}
	}
}

// decodeEnclosures reads the enclosures JSON column.
//
// The stored shape deliberately omits the synthesised ids: they are derived
// from the entry id and the position in the array, so a rewrite of the array
// (a progression save) cannot leave a stale id behind. EntryID and UserID are
// filled in from the row rather than stored, for the same reason.
func decodeEnclosures(record *core.Record, field, entryID, userID string) model.Enclosures {
	enclosures := model.Enclosures{}

	raw := record.Get(field)
	if raw == nil {
		return enclosures
	}

	var stored []struct {
		URL              string `json:"url"`
		MimeType         string `json:"mime_type"`
		Size             int64  `json:"size"`
		MediaProgression int64  `json:"media_progression"`
	}

	switch value := raw.(type) {
	case types.JSONRaw:
		if err := json.Unmarshal(value, &stored); err != nil {
			return enclosures
		}
	case []byte:
		if err := json.Unmarshal(value, &stored); err != nil {
			return enclosures
		}
	case []any:
		encoded, err := json.Marshal(value)
		if err != nil {
			return enclosures
		}
		if err := json.Unmarshal(encoded, &stored); err != nil {
			return enclosures
		}
	default:
		return enclosures
	}

	for index, item := range stored {
		enclosures = append(enclosures, &model.Enclosure{
			ID:               enclosureID(entryID, index),
			UserID:           userID,
			EntryID:          entryID,
			URL:              item.URL,
			MimeType:         item.MimeType,
			Size:             item.Size,
			MediaProgression: item.MediaProgression,
		})
	}

	return enclosures
}

// encodeEnclosures writes the enclosures column, dropping the derived ids.
func encodeEnclosures(enclosures model.Enclosures, entryID, userID string) []map[string]any {
	stored := make([]map[string]any, 0, len(enclosures))
	for index, enclosure := range enclosures {
		if enclosure == nil {
			continue
		}
		stored = append(stored, map[string]any{
			"url":               enclosure.URL,
			"mime_type":         enclosure.MimeType,
			"size":              enclosure.Size,
			"media_progression": enclosure.MediaProgression,
		})
		// Keep the derived id consistent with what a read will synthesise, so
		// a caller holding a model.Enclosure it just built sees the same value.
		enclosure.ID = enclosureID(entryID, index)
		enclosure.EntryID = entryID
		enclosure.UserID = userID
	}
	return stored
}

// enclosureID synthesises an enclosure's addressable id.
//
// A JSON column has no row id of its own, so the id is the entry id and the
// enclosure's ordinal. It is only ever used to address an enclosure in a URL
// (the playback-progression route), never to query, so a positional id is
// sufficient — and it stays stable as long as the feed keeps publishing its
// enclosures in the same order, which is the same assumption a media player
// already makes.
func enclosureID(entryID string, index int) string {
	return entryID + "-" + strconv.Itoa(index)
}

// ---------------------------------------------------------------------------
// Category
// ---------------------------------------------------------------------------

// recordToCategory converts a `miniflux_categories` row into a model.Category.
func recordToCategory(record *core.Record) *model.Category {
	return &model.Category{
		ID:           record.Id,
		UserID:       record.GetString("user"),
		Title:        record.GetString("title"),
		HideGlobally: record.GetBool("hide_globally"),
	}
}

// applyCategoryToRecord writes a model.Category onto a `miniflux_categories` row.
func applyCategoryToRecord(record *core.Record, category *model.Category) {
	record.Set("user", category.UserID)
	record.Set("title", category.Title)
	record.Set("hide_globally", category.HideGlobally)
}

// ---------------------------------------------------------------------------
// Icon
// ---------------------------------------------------------------------------

// recordToIcon converts a `miniflux_icons` row into a model.Icon.
//
// The bytes are base64 in a text column. A decode failure yields empty content
// rather than an error: a corrupt favicon must not stop a feed from rendering,
// and the UI already handles an icon with no bytes.
func recordToIcon(record *core.Record) *model.Icon {
	icon := &model.Icon{
		ID:         record.Id,
		Hash:       record.GetString("hash"),
		MimeType:   record.GetString("mime_type"),
		ExternalID: record.GetString("external_id"),
		// Presence flag and the id the icon route serves — see model.Icon.
		IconID:         1,
		ExternalIconID: record.Id,
	}

	if encoded := record.GetString("content"); encoded != "" {
		if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			icon.Content = decoded
		}
	}

	return icon
}

// applyIconToRecord writes a model.Icon onto a `miniflux_icons` row.
func applyIconToRecord(record *core.Record, icon *model.Icon) {
	record.Set("hash", icon.Hash)
	record.Set("mime_type", icon.MimeType)
	record.Set("content", base64.StdEncoding.EncodeToString(icon.Content))
	record.Set("external_id", icon.ExternalID)
}

// ---------------------------------------------------------------------------
// User preferences
// ---------------------------------------------------------------------------

// recordToUser converts a `miniflux_user_prefs` row into a model.User.
//
// IsAdmin is NOT read here: it is the PocketBase superuser flag, which the
// caller resolves per request. A row cannot grant it.
func recordToUser(record *core.Record) *model.User {
	return &model.User{
		ID: record.GetString("user"),

		Theme:             record.GetString("theme"),
		Language:          record.GetString("language"),
		Timezone:          record.GetString("timezone"),
		Stylesheet:        record.GetString("stylesheet"),
		CustomJS:          record.GetString("custom_js"),
		ExternalFontHosts: record.GetString("external_font_hosts"),

		EntryDirection:         record.GetString("entry_sorting_direction"),
		EntryOrder:             record.GetString("entry_sorting_order"),
		EntriesPerPage:         record.GetInt("entries_per_page"),
		GestureNav:             record.GetString("gesture_nav"),
		DisplayMode:            record.GetString("display_mode"),
		DefaultHomePage:        record.GetString("default_home_page"),
		CategoriesSortingOrder: record.GetString("categories_sorting_order"),
		MediaPlaybackRate:      record.GetFloat("media_playback_rate"),

		DefaultReadingSpeed: record.GetInt("default_reading_speed"),
		CJKReadingSpeed:     record.GetInt("cjk_reading_speed"),

		BlockFilterEntryRules: record.GetString("block_filter_entry_rules"),
		KeepFilterEntryRules:  record.GetString("keep_filter_entry_rules"),

		MarkReadOnView:                  record.GetBool("mark_read_on_view"),
		MarkReadOnMediaPlayerCompletion: record.GetBool("mark_read_on_media_player_completion"),
		AlwaysOpenExternalLinks:         record.GetBool("always_open_external_links"),
		OpenExternalLinksInNewTab:       record.GetBool("open_external_links_in_new_tab"),
		KeyboardShortcuts:               record.GetBool("keyboard_shortcuts"),
		ShowReadingTime:                 record.GetBool("show_reading_time"),
		EntrySwipe:                      record.GetBool("entry_swipe"),
	}
}

// applyUserToRecord writes a model.User's preferences onto a `miniflux_user_prefs`
// row.
//
// IsAdmin is deliberately not written: it is PocketBase's, and a preferences
// row that could set it would be a privilege escalation.
func applyUserToRecord(record *core.Record, user *model.User) {
	record.Set("user", user.ID)

	record.Set("theme", user.Theme)
	record.Set("language", user.Language)
	record.Set("timezone", user.Timezone)
	record.Set("stylesheet", user.Stylesheet)
	record.Set("custom_js", user.CustomJS)
	record.Set("external_font_hosts", user.ExternalFontHosts)

	record.Set("entry_sorting_direction", user.EntryDirection)
	record.Set("entry_sorting_order", user.EntryOrder)
	record.Set("entries_per_page", user.EntriesPerPage)
	record.Set("gesture_nav", user.GestureNav)
	record.Set("display_mode", user.DisplayMode)
	record.Set("default_home_page", user.DefaultHomePage)
	record.Set("categories_sorting_order", user.CategoriesSortingOrder)
	record.Set("media_playback_rate", user.MediaPlaybackRate)

	record.Set("default_reading_speed", user.DefaultReadingSpeed)
	record.Set("cjk_reading_speed", user.CJKReadingSpeed)

	record.Set("block_filter_entry_rules", user.BlockFilterEntryRules)
	record.Set("keep_filter_entry_rules", user.KeepFilterEntryRules)

	record.Set("mark_read_on_view", user.MarkReadOnView)
	record.Set("mark_read_on_media_player_completion", user.MarkReadOnMediaPlayerCompletion)
	record.Set("always_open_external_links", user.AlwaysOpenExternalLinks)
	record.Set("open_external_links_in_new_tab", user.OpenExternalLinksInNewTab)
	record.Set("keyboard_shortcuts", user.KeyboardShortcuts)
	record.Set("show_reading_time", user.ShowReadingTime)
	record.Set("entry_swipe", user.EntrySwipe)
}

// ---------------------------------------------------------------------------
// Shared helpers
// ---------------------------------------------------------------------------

// entryStatus normalises a status to one of the two the collection accepts.
//
// An unknown status is treated as unread rather than rejected: a caller that
// sends a typo should not have an entry vanish from the feed.
func entryStatus(status string) string {
	if strings.EqualFold(status, model.EntryStatusRead) {
		return model.EntryStatusRead
	}
	return model.EntryStatusUnread
}

// dateTimeOrZero converts a time to PocketBase's date type, mapping the zero
// time to an empty value.
//
// This matters for `next_check_at`: writing the zero time would store a date
// in year 1, which the cron scan would then read as "due since forever" and
// poll on every tick.
//
// `types.DateTime`'s own time field is unexported, so a struct literal cannot
// build one; the public `ParseDateTime` is the only way in, and it is what
// pb/connect's import helpers use for the same reason.
func dateTimeOrZero(value time.Time) types.DateTime {
	if value.IsZero() {
		return types.DateTime{}
	}
	parsed, _ := types.ParseDateTime(value)
	return parsed
}
