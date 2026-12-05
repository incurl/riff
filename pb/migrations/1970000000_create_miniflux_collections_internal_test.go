package migrations

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// minifluxCollections is every collection the Miniflux port creates, in
// creation (dependency) order.
var minifluxCollections = []string{
	"miniflux_categories",
	"miniflux_icons",
	"miniflux_feeds",
	"miniflux_entries",
	"miniflux_entry_tombstones",
	"miniflux_user_prefs",
}

// TestCreateMinifluxCollections pins the shape of the six collections that
// back the Miniflux v2 port in pb/miniflux.
//
// The assertions that matter are the ones a later change could silently break:
// the (feed, hash) unique index (entry dedup), the tombstone index (a deleted
// entry must not come back), the nil rules (the module is the only authority)
// and the Hidden credential columns.
func TestCreateMinifluxCollections(t *testing.T) {
	app := newTestApp(t)

	for _, name := range minifluxCollections {
		collection, err := app.FindCollectionByNameOrId(name)
		require.NoError(t, err, "the %s collection must exist", name)
		assert.Equal(t, name, collection.Name)

		// Server-only on every verb: the module's handlers are the only
		// authority on who may read a user's feeds and entries. A non-nil
		// rule here would open a second, weaker gate through PocketBase's
		// generic /api/collections/<name> surface.
		assert.Nil(t, collection.ListRule, "%s: the list rule must be nil", name)
		assert.Nil(t, collection.ViewRule, "%s: the view rule must be nil", name)
		assert.Nil(t, collection.CreateRule, "%s: the create rule must be nil", name)
		assert.Nil(t, collection.UpdateRule, "%s: the update rule must be nil", name)
		assert.Nil(t, collection.DeleteRule, "%s: the delete rule must be nil", name)
	}
}

// TestCreateMinifluxCollections_TheDedupInvariants pins the two unique indexes
// the refresh path rests on.
//
// (feed, hash) on entries is what makes a refresh idempotent: two concurrent
// refreshes of the same feed both insert the same item otherwise, and the
// reader sees it twice. (feed, hash) on tombstones is what stops a deleted
// entry from being recreated by the next poll.
func TestCreateMinifluxCollections_TheDedupInvariants(t *testing.T) {
	app := newTestApp(t)

	entries, err := app.FindCollectionByNameOrId("miniflux_entries")
	require.NoError(t, err)

	idx := findIndex(entries, "idx_miniflux_entries_feed_hash")
	require.NotNil(t, idx, "the (feed, hash) unique index must exist")
	assert.True(t, idx.Unique, "the (feed, hash) index must be unique")

	tombstones, err := app.FindCollectionByNameOrId("miniflux_entry_tombstones")
	require.NoError(t, err)

	tombstoneIdx := findIndex(tombstones, "idx_miniflux_tombstones_feed_hash")
	require.NotNil(t, tombstoneIdx, "the tombstone (feed, hash) unique index must exist")
	assert.True(t, tombstoneIdx.Unique, "the tombstone index must be unique")
}

// TestCreateMinifluxCollections_TheSchedulerIndex pins the index the cron scan
// reads: without it, every scheduler tick does a full table scan of
// miniflux_feeds.
func TestCreateMinifluxCollections_TheSchedulerIndex(t *testing.T) {
	app := newTestApp(t)

	feeds, err := app.FindCollectionByNameOrId("miniflux_feeds")
	require.NoError(t, err)

	idx := findIndex(feeds, "idx_miniflux_feeds_next_check")
	require.NotNil(t, idx, "the next_check_at index must exist")

	// A user cannot subscribe to the same feed URL twice.
	urlIdx := findIndex(feeds, "idx_miniflux_feeds_user_url")
	require.NotNil(t, urlIdx, "the (user, feed_url) index must exist")
	assert.True(t, urlIdx.Unique, "the (user, feed_url) index must be unique")
}

// TestCreateMinifluxCollections_TheCredentialsAreHidden pins that a feed's
// HTTP credentials and an entry's share code cannot leave through the generic
// collection API.
//
// A share code is the bearer credential of a shared entry, so it is as
// sensitive as a password.
func TestCreateMinifluxCollections_TheCredentialsAreHidden(t *testing.T) {
	app := newTestApp(t)

	feeds, err := app.FindCollectionByNameOrId("miniflux_feeds")
	require.NoError(t, err)

	for _, name := range []string{"cookie", "username", "password"} {
		field := feeds.Fields.GetByName(name)
		require.NotNil(t, field, "the %s field must exist", name)
		text, ok := field.(*core.TextField)
		require.True(t, ok, "%s must be a text field", name)
		assert.True(t, text.Hidden, "%s must be hidden", name)
	}

	entries, err := app.FindCollectionByNameOrId("miniflux_entries")
	require.NoError(t, err)

	shareField := entries.Fields.GetByName("share_code")
	require.NotNil(t, shareField, "the share_code field must exist")
	shareText, ok := shareField.(*core.TextField)
	require.True(t, ok, "share_code must be a text field")
	assert.True(t, shareText.Hidden, "share_code must be hidden")
}

// TestCreateMinifluxCollections_ThePortedColumnsExist pins the columns the port
// carries over from upstream's schema, so a rename in a later migration cannot
// silently drop a Miniflux business rule's storage.
//
// The seven rule columns are listed individually rather than looped: each one
// backs a distinct upstream feature (scraper, rewrite, blocklist, keeplist,
// block filter, keep filter, URL rewrite), and losing one is silent.
func TestCreateMinifluxCollections_ThePortedColumnsExist(t *testing.T) {
	app := newTestApp(t)

	feeds, err := app.FindCollectionByNameOrId("miniflux_feeds")
	require.NoError(t, err)

	for _, name := range []string{
		// Conditional GET.
		"etag_header",
		"last_modified_header",
		// The broken-feed state.
		"parsing_error_msg",
		"parsing_error_count",
		// The scheduler's clock.
		"checked_at",
		"next_check_at",
		// The seven rule columns.
		"scraper_rules",
		"rewrite_rules",
		"blocklist_rules",
		"keeplist_rules",
		"block_filter_entry_rules",
		"keep_filter_entry_rules",
		"urlrewrite_rules",
		// The per-feed polling override the port adds.
		"refresh_interval",
	} {
		assert.NotNil(t, feeds.Fields.GetByName(name), "miniflux_feeds must carry %s", name)
	}

	entries, err := app.FindCollectionByNameOrId("miniflux_entries")
	require.NoError(t, err)

	for _, name := range []string{
		"hash",
		"status",
		"starred",
		"content",
		"published_at",
		"changed_at",
		"reading_time",
		"tags",
		// Enclosures are a JSON column, not a collection: they are always read
		// with their entry and never queried alone.
		"enclosures",
	} {
		assert.NotNil(t, entries.Fields.GetByName(name), "miniflux_entries must carry %s", name)
	}

	prefs, err := app.FindCollectionByNameOrId("miniflux_user_prefs")
	require.NoError(t, err)

	for _, name := range []string{
		"theme",
		"language",
		"timezone",
		"entries_per_page",
		"entry_sorting_direction",
		"entry_sorting_order",
		"mark_read_on_view",
		"show_reading_time",
		"block_filter_entry_rules",
		"keep_filter_entry_rules",
	} {
		assert.NotNil(t, prefs.Fields.GetByName(name), "miniflux_user_prefs must carry %s", name)
	}
}

// TestCreateMinifluxCollections_OnePreferencesRowPerUser pins the unique index
// that keeps a user's preferences a single row.
func TestCreateMinifluxCollections_OnePreferencesRowPerUser(t *testing.T) {
	app := newTestApp(t)

	prefs, err := app.FindCollectionByNameOrId("miniflux_user_prefs")
	require.NoError(t, err)

	idx := findIndex(prefs, "idx_miniflux_user_prefs_user")
	require.NotNil(t, idx, "the unique user index must exist")
	assert.True(t, idx.Unique, "the user index must be unique")
}

// TestCreateMinifluxCollections_TheReservedViaSubstring pins the one column
// name that had to deviate from upstream.
//
// Upstream calls the flag `fetch_via_proxy`. PocketBase RESERVES the substring
// `_via_` in a field name, because a back-relation is named
// `<collection>_via_<field>` and the two would be indistinguishable
// (core/field.go's `checkForVia`). A field called `fetch_via_proxy` is refused
// at migration time, and because migrations run on bootstrap that refusal takes
// the whole instance down rather than failing a test somewhere.
//
// The port therefore names the column `use_proxy` and maps it back to the
// model's `FetchViaProxy` field, so no client sees the difference. This test
// exists so a later "make the column names match upstream" cleanup does not
// reintroduce the boot failure.
func TestCreateMinifluxCollections_TheReservedViaSubstring(t *testing.T) {
	app := newTestApp(t)

	feeds, err := app.FindCollectionByNameOrId("miniflux_feeds")
	require.NoError(t, err)

	assert.NotNil(t, feeds.Fields.GetByName("use_proxy"),
		"the proxy flag must be named use_proxy")
	assert.Nil(t, feeds.Fields.GetByName("fetch_via_proxy"),
		"fetch_via_proxy must never be a field name: PocketBase reserves _via_")

	// No field in any of the six collections may carry the reserved substring.
	for _, name := range minifluxCollections {
		collection, err := app.FindCollectionByNameOrId(name)
		require.NoError(t, err)
		for _, field := range collection.Fields {
			assert.NotContains(t, field.GetName(), "_via_",
				"%s.%s must not contain the reserved _via_ substring", name, field.GetName())
		}
	}
}

// TestCreateMinifluxCollectionsIsIdempotent pins that re-running the migration
// is safe, which PocketBase requires.
func TestCreateMinifluxCollectionsIsIdempotent(t *testing.T) {
	app := newTestApp(t)

	// The collections already exist from the initial migration run; running it
	// again must not fail and must not disturb them.
	require.NoError(t, runCreateMinifluxCollections(app), "the migration must be idempotent")

	for _, name := range minifluxCollections {
		collection, err := app.FindCollectionByNameOrId(name)
		require.NoError(t, err, "the %s collection must still exist", name)
		assert.Equal(t, name, collection.Name)
	}
}
