package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
)

// The Miniflux v2 port (pb/miniflux) stores its whole domain in PocketBase
// collections instead of Miniflux's own PostgreSQL schema. This migration
// creates the six collections the port needs.
//
// # Naming
//
// Every collection carries the `miniflux_` prefix, for the same reason the
// forum's carry `forum_`: the module owns its tables, and a prefix keeps a
// future rename from colliding with a host collection. PocketBase's
// collection-name rule is `^\w+$`, so the prefix must not contain a hyphen.
//
// # Access rules
//
// Every `*Rule` field is nil on every collection, which means "superuser
// only" to PocketBase's generic collection REST API. That is deliberate: the
// module's handlers are the ONLY authority on who may read or write a feed,
// an entry or a user's preferences. A non-nil rule here would be a second,
// weaker gate that the generic `/api/collections/miniflux_entries` surface
// would honour — and a caller must not be able to read another user's
// entries by going around the module.
//
// # Ids are PocketBase ids, not Miniflux's integers
//
// Upstream keys everything on `int64` ids. The port keys on PocketBase's
// 15-character record ids. Nothing in the port exposes an integer id, so the
// REST API's `{feedID}` path segments take the record id verbatim; the UI
// templates use the same value. This is the one wire-shape change from
// upstream, and it is the price of not running a second id space.
//
// # Enclosures are a JSON column
//
// Upstream has an `enclosures` table. An enclosure is ALWAYS read together
// with its entry and is never queried on its own, so a JSON column on
// `miniflux_entries` removes a join from the hottest read path (the entry
// list) at the cost of one field. `media_progression` writes still work:
// the array is rewritten in place. See pb/miniflux/model.go for the shape.
func init() {
	migrations.Register(runCreateMinifluxCollections, func(txApp core.App) error {
		for _, name := range []string{
			"miniflux_entries",
			"miniflux_entry_tombstones",
			"miniflux_feeds",
			"miniflux_categories",
			"miniflux_icons",
			"miniflux_user_prefs",
		} {
			collection, err := txApp.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			if err := txApp.Delete(collection); err != nil {
				return err
			}
		}
		return nil
	})
}

// runCreateMinifluxCollections creates the six collections.
//
// It is a named function (rather than an inline closure) so the idempotency
// test can call it directly — the same shape as
// 1920000000_create_bark_devices.go.
//
// Creation order matters: `miniflux_feeds` references `miniflux_categories`
// and `miniflux_icons`, and `miniflux_entries` references `miniflux_feeds`,
// so the referenced collections are created first.
func runCreateMinifluxCollections(txApp core.App) error {
	// Idempotency: re-running migrations is a supported PocketBase path.
	// The presence of the LAST collection created implies all of them.
	if existing, err := txApp.FindCollectionByNameOrId("miniflux_user_prefs"); err == nil && existing != nil {
		return nil
	}

	users, err := txApp.FindCollectionByNameOrId("users")
	if err != nil {
		return err
	}

	// --- miniflux_categories -------------------------------------------
	//
	// Upstream's `categories` table: one row per user per title. A category
	// is the folder a feed is filed under; Miniflux's sidebar and its
	// unread/starred pages are organised by it.
	categories := core.NewBaseCollection("miniflux_categories")
	categories.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	categories.Fields.Add(&core.TextField{
		Name:     "title",
		Required: true,
		Max:      255,
	})
	// HideGlobally hides the category's feeds from the "all feeds" views.
	categories.Fields.Add(&core.BoolField{Name: "hide_globally"})
	categories.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	categories.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})
	// A user cannot hold two categories with the same title: upstream's
	// `AnotherCategoryExists` enforces it in the handler, and the index makes
	// it true under concurrency too.
	categories.AddIndex("idx_miniflux_categories_user_title", true, "user, title", "")

	// --- miniflux_icons ------------------------------------------------
	//
	// Upstream's `icons` table plus the `feed_icons` junction. The port keeps
	// the junction's meaning by pointing `miniflux_feeds.icon` at one row, so
	// two feeds with the same favicon still share it (upstream dedupes on the
	// content hash).
	icons := core.NewBaseCollection("miniflux_icons")
	icons.Fields.Add(&core.TextField{
		Name:     "hash",
		Required: true,
		Max:      64,
	})
	icons.Fields.Add(&core.TextField{
		Name: "mime_type",
		Max:  128,
	})
	// The bytes, base64-encoded. A text column rather than a FileField: the
	// icon is small (upstream caps it), it is written once and read with its
	// feed, and a FileField would put it behind PocketBase's file server,
	// which the module does not own at its mount path.
	icons.Fields.Add(&core.TextField{Name: "content"})
	// The URL the icon was discovered at, so a re-check can skip the fetch.
	icons.Fields.Add(&core.TextField{Name: "external_id", Max: 500})
	icons.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	icons.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})
	icons.AddIndex("idx_miniflux_icons_hash", true, "hash", "")

	// --- miniflux_feeds ------------------------------------------------
	//
	// One row per USER SUBSCRIPTION, exactly as upstream: Miniflux does not
	// share a feed between users, which is why `entries.user_id` exists. The
	// port preserves that, because the read/starred status is per user and
	// sharing the row would make two users' read state collide.
	feeds := core.NewBaseCollection("miniflux_feeds")
	feeds.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	feeds.Fields.Add(&core.RelationField{
		Name:          "category",
		CollectionId:  categories.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	feeds.Fields.Add(&core.TextField{
		Name:     "feed_url",
		Required: true,
		Max:      2000,
	})
	feeds.Fields.Add(&core.TextField{Name: "site_url", Max: 2000})
	feeds.Fields.Add(&core.TextField{Name: "title", Max: 1000})
	feeds.Fields.Add(&core.TextField{Name: "description"})
	feeds.Fields.Add(&core.TextField{Name: "language", Max: 32})

	// The scheduler's two clocks. `next_check_at` is what the cron scan reads,
	// so it is indexed; `checked_at` is what the UI and /flux/status report.
	feeds.Fields.Add(&core.DateField{Name: "checked_at"})
	feeds.Fields.Add(&core.DateField{Name: "next_check_at"})

	// Conditional-GET state. Sending these back is what lets a feed answer
	// 304 and cost nothing, which is the difference between a poller that
	// scales and one that does not.
	feeds.Fields.Add(&core.TextField{Name: "etag_header", Max: 500})
	feeds.Fields.Add(&core.TextField{Name: "last_modified_header", Max: 500})

	// The broken-feed state. `parsing_error_count` drives both the UI's
	// "this feed is broken" affordance and the scheduler's ordering (upstream
	// sorts by it descending so broken feeds are retried less often).
	feeds.Fields.Add(&core.TextField{Name: "parsing_error_msg"})
	feeds.Fields.Add(&core.NumberField{Name: "parsing_error_count", OnlyInt: true})

	// The seven rule columns, verbatim from upstream. A rule is a block of
	// newline-separated directives (scraper selectors, rewrite rules, block /
	// keep filters); the port keeps them as opaque text so upstream's own
	// parsers stay the only thing that understands them.
	for _, name := range []string{
		"scraper_rules",
		"rewrite_rules",
		"blocklist_rules",
		"keeplist_rules",
		"block_filter_entry_rules",
		"keep_filter_entry_rules",
		"urlrewrite_rules",
	} {
		feeds.Fields.Add(&core.TextField{Name: name})
	}

	// Per-feed HTTP credentials and identity. `cookie`, `username` and
	// `password` are Hidden so they never leave through the generic API.
	feeds.Fields.Add(&core.TextField{Name: "user_agent", Max: 500})
	feeds.Fields.Add(&core.TextField{Name: "cookie", Hidden: true})
	feeds.Fields.Add(&core.TextField{Name: "username", Hidden: true})
	feeds.Fields.Add(&core.TextField{Name: "password", Hidden: true})
	feeds.Fields.Add(&core.TextField{Name: "proxy_url", Max: 2000})

	// The per-feed behaviour flags, one BoolField each.
	//
	// Every name but one is upstream's column name verbatim. The exception is
	// `use_proxy`, which upstream calls `fetch_via_proxy`: PocketBase RESERVES
	// the substring `_via_` in a field name, because a back-relation is named
	// `<collection>_via_<field>` and the two would be indistinguishable
	// (core/field.go's `checkForVia`). A field called `fetch_via_proxy` is
	// rejected at migration time with `fields: (30: (name: The value cannot
	// contain "_via_"..).)`, which takes the whole instance down at bootstrap.
	// Nothing in the port exposes this name on the wire — the UI template and
	// the REST API read it through the model's `FetchViaProxy` field — so the
	// rename is invisible to a client.
	for _, name := range []string{
		"disabled",
		"no_media_player",
		"ignore_http_cache",
		"allow_self_signed_certificates",
		"use_proxy",
		"hide_globally",
		"disable_http2",
		"crawler",
		"ignore_entry_updates",
	} {
		feeds.Fields.Add(&core.BoolField{Name: name})
	}

	// A per-feed polling interval in MINUTES, overriding the instance's
	// scheduler. Zero means "use the instance scheduler", which is what a feed
	// that has never been tuned wants. This column does not exist upstream;
	// it is the per-feed knob the port adds.
	feeds.Fields.Add(&core.NumberField{Name: "refresh_interval", OnlyInt: true})

	feeds.Fields.Add(&core.RelationField{
		Name:         "icon",
		CollectionId: icons.Id,
		MaxSelect:    1,
	})
	feeds.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	feeds.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})

	// The same user cannot subscribe to the same feed URL twice (upstream's
	// `FeedURLExists`). The cron scan reads `next_check_at`; the sidebar reads
	// a user's feeds by category.
	feeds.AddIndex("idx_miniflux_feeds_user_url", true, "user, feed_url", "")
	feeds.AddIndex("idx_miniflux_feeds_next_check", false, "next_check_at", "")
	feeds.AddIndex("idx_miniflux_feeds_user_category", false, "user, category", "")

	// --- miniflux_entries ----------------------------------------------
	//
	// Upstream's `entries` table. `hash` is the dedup key upstream computes
	// from the item's GUID / URL / content; the unique index on (feed, hash)
	// is what makes a refresh idempotent, and it is the invariant the whole
	// refresh path rests on.
	entries := core.NewBaseCollection("miniflux_entries")
	entries.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	entries.Fields.Add(&core.RelationField{
		Name:          "feed",
		CollectionId:  feeds.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	entries.Fields.Add(&core.TextField{
		Name:     "hash",
		Required: true,
		Max:      64,
	})
	entries.Fields.Add(&core.SelectField{
		Name:     "status",
		Required: true,
		Values:   []string{"unread", "read"},
	})
	// The bookmark. Upstream calls it `starred`; the UI calls the page
	// "Starred". The port keeps upstream's column name.
	entries.Fields.Add(&core.BoolField{Name: "starred"})
	entries.Fields.Add(&core.TextField{Name: "title"})
	entries.Fields.Add(&core.TextField{Name: "url", Max: 2000})
	entries.Fields.Add(&core.TextField{Name: "comments_url", Max: 2000})
	entries.Fields.Add(&core.TextField{Name: "author"})
	entries.Fields.Add(&core.TextField{Name: "language", Max: 32})
	// The share code is the bearer credential of a shared entry, so it is
	// Hidden: only the module's own share route may hand it out.
	entries.Fields.Add(&core.TextField{Name: "share_code", Max: 64, Hidden: true})
	// The SANITIZED content. Nothing is written here that has not been through
	// the sanitizer — the raw feed HTML is never persisted.
	entries.Fields.Add(&core.TextField{Name: "content", Max: minifluxEntryContentMax})
	entries.Fields.Add(&core.DateField{Name: "published_at"})
	entries.Fields.Add(&core.DateField{Name: "changed_at"})
	entries.Fields.Add(&core.NumberField{Name: "reading_time", OnlyInt: true})
	entries.Fields.Add(&core.JSONField{Name: "tags"})
	// [{url, mime_type, size, media_progression}] — see the file comment.
	entries.Fields.Add(&core.JSONField{Name: "enclosures"})
	entries.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	entries.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})

	// THE dedup invariant. Without it two concurrent refreshes of the same
	// feed both insert the same item and the reader sees it twice.
	entries.AddIndex("idx_miniflux_entries_feed_hash", true, "feed, hash", "")
	// The unread page: a user's unread entries, newest first.
	entries.AddIndex("idx_miniflux_entries_user_status_published", false, "user, status, published_at", "")
	// The starred page.
	entries.AddIndex("idx_miniflux_entries_user_starred", false, "user, starred", "")
	// The "all entries" listing and the feed's own page.
	entries.AddIndex("idx_miniflux_entries_user_published", false, "user, published_at", "")
	entries.AddIndex("idx_miniflux_entries_feed_published", false, "feed, published_at", "")

	// --- miniflux_entry_tombstones -------------------------------------
	//
	// Upstream's `entry_tombstones`: when a reader deletes an entry, the
	// (feed, hash) pair is recorded so the NEXT refresh does not recreate it
	// (storage/entry.go's `ErrEntryTombstoned`). This is a business rule, not
	// an optimisation — without it every deleted entry comes back on the next
	// poll.
	tombstones := core.NewBaseCollection("miniflux_entry_tombstones")
	tombstones.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	tombstones.Fields.Add(&core.RelationField{
		Name:          "feed",
		CollectionId:  feeds.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	tombstones.Fields.Add(&core.TextField{
		Name:     "hash",
		Required: true,
		Max:      64,
	})
	tombstones.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	tombstones.AddIndex("idx_miniflux_tombstones_feed_hash", true, "feed, hash", "")

	// --- miniflux_user_prefs -------------------------------------------
	//
	// Upstream's `users` table MINUS everything PocketBase already owns:
	// username, password, is_admin, google_id, openid_connect_id,
	// last_login_at and the sessions/api_keys tables are all gone, because
	// PocketBase's auth collections and `memos_pat_*` tokens replace them.
	// What is left is the reading experience, which PocketBase knows nothing
	// about and which is therefore worth a row of its own.
	prefs := core.NewBaseCollection("miniflux_user_prefs")
	prefs.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	// Presentation.
	prefs.Fields.Add(&core.TextField{Name: "theme", Max: 64})
	prefs.Fields.Add(&core.TextField{Name: "language", Max: 32})
	prefs.Fields.Add(&core.TextField{Name: "timezone", Max: 64})
	prefs.Fields.Add(&core.TextField{Name: "stylesheet", Max: 64})
	// Operator-supplied JS/CSS injected into every page. It is the reader's
	// own content and stays as plain text, exactly as upstream stores it.
	prefs.Fields.Add(&core.TextField{Name: "custom_js"})
	prefs.Fields.Add(&core.TextField{Name: "external_font_hosts"})

	// Listing behaviour.
	prefs.Fields.Add(&core.TextField{Name: "entry_sorting_direction", Max: 16})
	prefs.Fields.Add(&core.TextField{Name: "entry_sorting_order", Max: 32})
	prefs.Fields.Add(&core.NumberField{Name: "entries_per_page", OnlyInt: true})
	prefs.Fields.Add(&core.TextField{Name: "display_mode", Max: 32})
	prefs.Fields.Add(&core.TextField{Name: "default_home_page", Max: 64})
	prefs.Fields.Add(&core.TextField{Name: "categories_sorting_order", Max: 32})
	prefs.Fields.Add(&core.TextField{Name: "gesture_nav", Max: 32})

	// Reading speed, used to estimate an entry's reading time.
	prefs.Fields.Add(&core.NumberField{Name: "default_reading_speed", OnlyInt: true})
	prefs.Fields.Add(&core.NumberField{Name: "cjk_reading_speed", OnlyInt: true})
	prefs.Fields.Add(&core.NumberField{Name: "media_playback_rate"})

	// The reader's OWN filter rules, applied on top of every feed's.
	prefs.Fields.Add(&core.TextField{Name: "block_filter_entry_rules"})
	prefs.Fields.Add(&core.TextField{Name: "keep_filter_entry_rules"})

	// Behaviour toggles, one BoolField each, names as upstream.
	for _, name := range []string{
		"mark_read_on_view",
		"mark_read_on_media_player_completion",
		"always_open_external_links",
		"open_external_links_in_new_tab",
		"keyboard_shortcuts",
		"show_reading_time",
		"entry_swipe",
	} {
		prefs.Fields.Add(&core.BoolField{Name: name})
	}

	prefs.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	prefs.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})
	// One preferences row per user.
	prefs.AddIndex("idx_miniflux_user_prefs_user", true, "user", "")

	for _, collection := range []*core.Collection{
		categories,
		icons,
		feeds,
		entries,
		tombstones,
		prefs,
	} {
		// Server-only on every verb. See the file comment.
		collection.ListRule = nil
		collection.ViewRule = nil
		collection.CreateRule = nil
		collection.UpdateRule = nil
		collection.DeleteRule = nil
	}

	// Saved one at a time so a failure names the collection that failed, and
	// in dependency order so each relation's target already exists.
	for _, collection := range []*core.Collection{
		categories,
		icons,
		feeds,
		entries,
		tombstones,
		prefs,
	} {
		if err := txApp.Save(collection); err != nil {
			return err
		}
	}

	return nil
}
