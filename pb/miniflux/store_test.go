package miniflux

import (
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
	"github.com/incurl/riff/pb/miniflux/model"

	// Register riff's Go migrations, exactly as main.go does. Without the
	// blank import `RunAllMigrations` has nothing to run and every collection
	// lookup fails with "no such table: _collections".
	_ "github.com/incurl/riff/pb/migrations"
)

// newTestApp boots a real PocketBase app with riff's migrations, so the six
// miniflux_* collections exist exactly as they do in production.
//
// `DisableLogPersistence` is not optional: PocketBase's own log batch writer
// keeps writing into the data directory from a goroutine nobody joins, and a
// test's t.TempDir() cleanup then fails with "directory not empty" — landing
// on whichever test happens to be running. See internal/testutil/pocketbase.go.
func newTestApp(t *testing.T) core.App {
	t.Helper()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "riff_miniflux_store_test",
	})
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	require.NoError(t, app.Bootstrap())
	testutil.DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations())

	return app
}

// newTestUser creates a `users` record, which is what a Miniflux feed user IS.
func newTestUser(t *testing.T, app core.App, username string) *core.Record {
	t.Helper()

	collection, err := app.FindCachedCollectionByNameOrId("users")
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("username", username)
	record.Set("email", username+"@example.org")
	record.Set("password", "a-very-long-password-1")
	record.Set("passwordConfirm", "a-very-long-password-1")
	require.NoError(t, app.Save(record))

	return record
}

// testCategory returns a user's category, creating it on first use.
//
// A user holds ONE category per title (the (user, title) unique index), so a
// helper that created a fresh "All" for every feed would be refused by the
// index on the second call — which is the index working, not a bug in it.
func testCategory(t *testing.T, store *Store, userID string) *model.Category {
	t.Helper()

	category, err := store.CategoryByTitle(userID, "All")
	if err == nil {
		return category
	}
	require.ErrorIs(t, err, ErrNotFound)

	category = &model.Category{UserID: userID, Title: "All"}
	require.NoError(t, store.CreateCategory(category))

	return category
}

// newTestFeed creates a feed for a user, filing it under their category.
func newTestFeed(t *testing.T, store *Store, userID, feedURL string) *model.Feed {
	t.Helper()

	feed := &model.Feed{
		UserID:   userID,
		FeedURL:  feedURL,
		Title:    "A feed",
		Category: testCategory(t, store, userID),
	}
	require.NoError(t, store.CreateFeed(feed))

	return feed
}

// TestStore_TheFeedRoundTripsEveryPortedColumn pins that a feed survives a
// write and a read with every field intact.
//
// This is the test that catches a column the migration created but the
// conversion forgot: a silently dropped field reads as an empty string rather
// than as an error, so nothing else would notice.
func TestStore_TheFeedRoundTripsEveryPortedColumn(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	feed.SiteURL = "https://example.org/"
	feed.Description = "A description"
	feed.Language = "en"
	feed.EtagHeader = `W/"abc"`
	feed.LastModifiedHeader = "Wed, 21 Oct 2015 07:28:00 GMT"
	feed.ParsingErrorMsg = "boom"
	feed.ParsingErrorCount = 3
	feed.ScraperRules = "article"
	feed.RewriteRules = "add_image_title"
	feed.BlocklistRules = "block"
	feed.KeeplistRules = "keep"
	feed.BlockFilterEntryRules = "EntryTitle: spam"
	feed.KeepFilterEntryRules = "EntryTitle: news"
	feed.URLRewriteRules = "rewrite"
	feed.UserAgent = "Custom/1.0"
	feed.Cookie = "a=b"
	feed.Username = "user"
	feed.Password = "secret"
	feed.ProxyURL = "http://proxy.example:3128"
	feed.Disabled = true
	feed.NoMediaPlayer = true
	feed.IgnoreHTTPCache = true
	feed.AllowSelfSignedCertificates = true
	feed.FetchViaProxy = true
	feed.HideGlobally = true
	feed.DisableHTTP2 = true
	feed.Crawler = true
	feed.IgnoreEntryUpdates = true
	feed.RefreshInterval = 45
	feed.CheckedAt = time.Now().UTC().Truncate(time.Millisecond)
	feed.NextCheckAt = time.Now().UTC().Add(time.Hour).Truncate(time.Millisecond)
	require.NoError(t, store.UpdateFeed(feed))

	read, err := store.FeedByID(user.Id, feed.ID)
	require.NoError(t, err)

	assert.Equal(t, feed.FeedURL, read.FeedURL)
	assert.Equal(t, feed.SiteURL, read.SiteURL)
	assert.Equal(t, feed.Description, read.Description)
	assert.Equal(t, feed.Language, read.Language)
	assert.Equal(t, feed.EtagHeader, read.EtagHeader)
	assert.Equal(t, feed.LastModifiedHeader, read.LastModifiedHeader)
	assert.Equal(t, feed.ParsingErrorMsg, read.ParsingErrorMsg)
	assert.Equal(t, feed.ParsingErrorCount, read.ParsingErrorCount)
	assert.Equal(t, feed.ScraperRules, read.ScraperRules)
	assert.Equal(t, feed.RewriteRules, read.RewriteRules)
	assert.Equal(t, feed.BlocklistRules, read.BlocklistRules)
	assert.Equal(t, feed.KeeplistRules, read.KeeplistRules)
	assert.Equal(t, feed.BlockFilterEntryRules, read.BlockFilterEntryRules)
	assert.Equal(t, feed.KeepFilterEntryRules, read.KeepFilterEntryRules)
	assert.Equal(t, feed.URLRewriteRules, read.URLRewriteRules)
	assert.Equal(t, feed.UserAgent, read.UserAgent)
	assert.Equal(t, feed.Cookie, read.Cookie)
	assert.Equal(t, feed.Username, read.Username)
	assert.Equal(t, feed.Password, read.Password)
	assert.Equal(t, feed.ProxyURL, read.ProxyURL)

	assert.True(t, read.Disabled)
	assert.True(t, read.NoMediaPlayer)
	assert.True(t, read.IgnoreHTTPCache)
	assert.True(t, read.AllowSelfSignedCertificates)
	// The column is `use_proxy` (PocketBase reserves `_via_`); the model must
	// still read it back as FetchViaProxy.
	assert.True(t, read.FetchViaProxy, "the use_proxy column must read back as FetchViaProxy")
	assert.True(t, read.HideGlobally)
	assert.True(t, read.DisableHTTP2)
	assert.True(t, read.Crawler)
	assert.True(t, read.IgnoreEntryUpdates)
	assert.Equal(t, 45, read.RefreshInterval)

	assert.WithinDuration(t, feed.CheckedAt, read.CheckedAt, time.Second)
	assert.WithinDuration(t, feed.NextCheckAt, read.NextCheckAt, time.Second)
}

// TestStore_AnotherUsersFeedIsNotFound pins the scoping rule every read in the
// store depends on.
//
// The answer must be ErrNotFound and NOT a distinct permission error: a caller
// that could tell "no such feed" from "not your feed" would have an existence
// oracle for other users' feed ids.
func TestStore_AnotherUsersFeedIsNotFound(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	owner := newTestUser(t, app, "owner")
	other := newTestUser(t, app, "other")

	feed := newTestFeed(t, store, owner.Id, "https://example.org/feed.xml")

	_, err := store.FeedByID(other.Id, feed.ID)
	assert.ErrorIs(t, err, ErrNotFound, "another user's feed must be indistinguishable from a missing one")

	// The owner can still read it.
	read, err := store.FeedByID(owner.Id, feed.ID)
	require.NoError(t, err)
	assert.Equal(t, feed.ID, read.ID)
}

// TestStore_TheEntryDedupKeyIsTheHash pins the invariant the whole refresh path
// rests on: the same (feed, hash) cannot be stored twice.
func TestStore_TheEntryDedupKeyIsTheHash(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	first := &model.Entry{
		UserID: user.Id,
		FeedID: feed.ID,
		Hash:   "hash-1",
		Status: model.EntryStatusUnread,
		Title:  "First",
	}
	require.NoError(t, store.CreateEntry(first))
	require.NotEmpty(t, first.ID, "the entry must receive an id")

	exists, err := store.EntryExists(feed.ID, "hash-1")
	require.NoError(t, err)
	assert.True(t, exists)

	// A second insert of the same (feed, hash) must be refused by the unique
	// index rather than creating a duplicate the reader would see twice.
	second := &model.Entry{
		UserID: user.Id,
		FeedID: feed.ID,
		Hash:   "hash-1",
		Status: model.EntryStatusUnread,
		Title:  "Second",
	}
	assert.Error(t, store.CreateEntry(second), "the (feed, hash) unique index must refuse a duplicate")
}

// TestStore_ADeletedEntryIsNotRecreated pins the tombstone rule.
//
// Without it, every entry a reader deletes comes back on the next poll, which
// makes deletion look broken rather than merely undone.
func TestStore_ADeletedEntryIsNotRecreated(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := &model.Entry{
		UserID: user.Id,
		FeedID: feed.ID,
		Hash:   "hash-1",
		Status: model.EntryStatusUnread,
	}
	require.NoError(t, store.CreateEntry(entry))

	// The reader deletes the entry, which records the tombstone.
	require.NoError(t, store.tombstone(user.Id, feed.ID, entry.Hash))

	isNew, err := store.IsNewEntry(feed.ID, entry.Hash)
	require.NoError(t, err)
	assert.False(t, isNew, "a tombstoned entry must not be treated as new")

	// And a refresh that tries to create it is refused, distinctly, so the
	// caller can tell "skipped on purpose" from "written".
	again := &model.Entry{
		UserID: user.Id,
		FeedID: feed.ID,
		Hash:   entry.Hash,
		Status: model.EntryStatusUnread,
	}
	assert.ErrorIs(t, store.CreateEntry(again), ErrEntryTombstoned)
}

// TestStore_TheEnclosuresRoundTrip pins the JSON column's read and write.
//
// The ids are synthesised from the entry id and the position, so the test
// pins that a read produces the same ids the caller saw, which is what the
// playback-progression route addresses.
func TestStore_TheEnclosuresRoundTrip(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := &model.Entry{
		UserID: user.Id,
		FeedID: feed.ID,
		Hash:   "hash-1",
		Status: model.EntryStatusUnread,
		Enclosures: model.Enclosures{
			{URL: "https://example.org/a.mp3", MimeType: "audio/mpeg", Size: 1234},
			{URL: "https://example.org/b.mp4", MimeType: "video/mp4", Size: 5678, MediaProgression: 42},
		},
		Tags: []string{"go", "rss"},
	}
	require.NoError(t, store.CreateEntry(entry))

	read, err := store.EntryByID(user.Id, entry.ID)
	require.NoError(t, err)

	require.Len(t, read.Enclosures, 2)
	assert.Equal(t, "https://example.org/a.mp3", read.Enclosures[0].URL)
	assert.Equal(t, "audio/mpeg", read.Enclosures[0].MimeType)
	assert.Equal(t, int64(1234), read.Enclosures[0].Size)
	assert.Equal(t, int64(0), read.Enclosures[0].MediaProgression)
	assert.Equal(t, int64(42), read.Enclosures[1].MediaProgression)

	// The derived ids must address the enclosure and be unique within the
	// entry.
	assert.NotEmpty(t, read.Enclosures[0].ID)
	assert.NotEqual(t, read.Enclosures[0].ID, read.Enclosures[1].ID)
	assert.Equal(t, read.ID, read.Enclosures[0].EntryID)

	assert.Equal(t, []string{"go", "rss"}, read.Tags)
}

// TestStore_ThePlayerSourcesAreTheSameKind pins upstream's media-player rule: a
// video enclosure must not be offered an audio source as a fallback, because a
// browser would play the audio and show no picture.
func TestStore_ThePlayerSourcesAreTheSameKind(t *testing.T) {
	enclosures := model.Enclosures{
		{URL: "https://example.org/a.mp3", MimeType: "audio/mpeg"},
		{URL: "https://example.org/b.mp4", MimeType: "video/mp4"},
		{URL: "https://example.org/c.mp4", MimeType: "video/mp4"},
	}

	// The first playable enclosure is the audio one, so only audio sources
	// follow it.
	sources := enclosures.MediaPlayerSources()
	require.Len(t, sources, 1)
	assert.Equal(t, "https://example.org/a.mp3", sources[0].URL)

	assert.True(t, enclosures.ContainsAudioOrVideo())
	assert.NotNil(t, enclosures.FindMediaPlayerEnclosure())

	// An image-only entry has no playable enclosure at all.
	images := model.Enclosures{{URL: "https://example.org/a.png", MimeType: "image/png"}}
	assert.Nil(t, images.FindMediaPlayerEnclosure())
	assert.False(t, images.ContainsAudioOrVideo())
}

// TestStore_TheStatusAndStarredUpdatesAreScoped pins that a bulk status change
// cannot touch another user's entries, and reports how many rows changed.
func TestStore_TheStatusAndStarredUpdatesAreScoped(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	owner := newTestUser(t, app, "owner")
	other := newTestUser(t, app, "other")
	feed := newTestFeed(t, store, owner.Id, "https://example.org/feed.xml")

	mine := &model.Entry{UserID: owner.Id, FeedID: feed.ID, Hash: "h1", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(mine))

	// The other user has their own feed and entry.
	otherFeed := newTestFeed(t, store, other.Id, "https://other.example.org/feed.xml")
	theirs := &model.Entry{UserID: other.Id, FeedID: otherFeed.ID, Hash: "h2", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(theirs))

	// The owner names BOTH ids; only their own may change.
	changed, err := store.SetEntriesStatus(owner.Id, []string{mine.ID, theirs.ID}, model.EntryStatusRead)
	require.NoError(t, err)
	assert.Equal(t, 1, changed, "only the caller's own entry may change")

	readBack, err := store.EntryByID(owner.Id, mine.ID)
	require.NoError(t, err)
	assert.Equal(t, model.EntryStatusRead, readBack.Status)

	stillUnread, err := store.EntryByID(other.Id, theirs.ID)
	require.NoError(t, err)
	assert.Equal(t, model.EntryStatusUnread, stillUnread.Status,
		"another user's entry must not be touched by a bulk status change")

	// Bookmarking is scoped the same way.
	require.NoError(t, store.SetEntriesStarred(owner.Id, []string{mine.ID, theirs.ID}, true))
	starred, err := store.EntryByID(owner.Id, mine.ID)
	require.NoError(t, err)
	assert.True(t, starred.Starred)

	notStarred, err := store.EntryByID(other.Id, theirs.ID)
	require.NoError(t, err)
	assert.False(t, notStarred.Starred)
}

// TestStore_TheStatusUpdateSkipsRowsAlreadyInThatState pins the "how many
// changed" count the API reports: re-marking a read entry read changes nothing.
func TestStore_TheStatusUpdateSkipsRowsAlreadyInThatState(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := &model.Entry{UserID: user.Id, FeedID: feed.ID, Hash: "h1", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(entry))

	first, err := store.SetEntriesStatus(user.Id, []string{entry.ID}, model.EntryStatusRead)
	require.NoError(t, err)
	assert.Equal(t, 1, first)

	second, err := store.SetEntriesStatus(user.Id, []string{entry.ID}, model.EntryStatusRead)
	require.NoError(t, err)
	assert.Equal(t, 0, second, "an entry already read must not be counted as changed")
}

// TestStore_AFeedUpdateDoesNotResetTheReadersState pins the rule that keeps a
// republishing feed from undoing a reader's work.
//
// A feed that re-sends an item it already sent must not mark a read entry
// unread again, and must not un-star it — those columns belong to the reader,
// not to the feed.
func TestStore_AFeedUpdateDoesNotResetTheReadersState(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := &model.Entry{
		UserID:  user.Id,
		FeedID:  feed.ID,
		Hash:    "h1",
		Status:  model.EntryStatusUnread,
		Title:   "Original title",
		Content: "Original content",
	}
	require.NoError(t, store.CreateEntry(entry))

	// The reader reads and bookmarks it.
	_, err := store.SetEntriesStatus(user.Id, []string{entry.ID}, model.EntryStatusRead)
	require.NoError(t, err)
	require.NoError(t, store.SetEntriesStarred(user.Id, []string{entry.ID}, true))

	// The feed republishes the item with new text.
	entry.Title = "Updated title"
	entry.Content = "Updated content"
	require.NoError(t, store.UpdateEntryContent(entry))

	read, err := store.EntryByID(user.Id, entry.ID)
	require.NoError(t, err)

	assert.Equal(t, "Updated title", read.Title, "the feed's new content must be applied")
	assert.Equal(t, model.EntryStatusRead, read.Status, "the reader's read state must survive")
	assert.True(t, read.Starred, "the reader's bookmark must survive")
}

// TestStore_TheDueFeedsScanReadsTheSchedulerClock pins the cron scan's query.
//
// A feed whose next check is in the future must not be selected, and a
// disabled feed must never be selected however overdue it is.
func TestStore_TheDueFeedsScanReadsTheSchedulerClock(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	due := newTestFeed(t, store, user.Id, "https://due.example.org/feed.xml")
	due.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(due))

	notDue := newTestFeed(t, store, user.Id, "https://future.example.org/feed.xml")
	notDue.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(notDue))

	disabled := newTestFeed(t, store, user.Id, "https://disabled.example.org/feed.xml")
	disabled.NextCheckAt = time.Now().Add(-time.Hour)
	disabled.Disabled = true
	require.NoError(t, store.UpdateFeed(disabled))

	// No error limit, so only the clock and the disabled flag decide.
	feeds, err := store.DueFeeds(time.Now(), 100, 0)
	require.NoError(t, err)

	urls := map[string]bool{}
	for _, feed := range feeds {
		urls[feed.FeedURL] = true
	}

	assert.True(t, urls["https://due.example.org/feed.xml"], "an overdue feed must be selected")
	assert.False(t, urls["https://future.example.org/feed.xml"], "a feed not yet due must not be selected")
	assert.False(t, urls["https://disabled.example.org/feed.xml"], "a disabled feed must never be selected")
}

// TestStore_TheDueFeedsScanSkipsFeedsOverTheErrorLimit pins upstream's
// mechanism for keeping a dead feed from consuming a worker on every tick.
//
// The rule is a SKIP, not a deprioritisation: `parsing_error_count < limit`
// removes the feed from the batch entirely. Ordering alone would not be enough,
// because a dead feed's `next_check_at` keeps moving into the past and it would
// otherwise be the MOST overdue candidate on every tick.
func TestStore_TheDueFeedsScanSkipsFeedsOverTheErrorLimit(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	healthy := newTestFeed(t, store, user.Id, "https://healthy.example.org/feed.xml")
	healthy.NextCheckAt = time.Now().Add(-time.Hour)
	require.NoError(t, store.UpdateFeed(healthy))

	broken := newTestFeed(t, store, user.Id, "https://broken.example.org/feed.xml")
	broken.NextCheckAt = time.Now().Add(-time.Hour)
	broken.ParsingErrorCount = 10
	require.NoError(t, store.UpdateFeed(broken))

	// With an error limit of 5, the feed that failed 10 times is skipped.
	feeds, err := store.DueFeeds(time.Now(), 100, 5)
	require.NoError(t, err)
	require.Len(t, feeds, 1)
	assert.Equal(t, "https://healthy.example.org/feed.xml", feeds[0].FeedURL)

	// With no limit (0), both are polled — which is upstream's behaviour when
	// POLLING_PARSING_ERROR_LIMIT is unset.
	feeds, err = store.DueFeeds(time.Now(), 100, 0)
	require.NoError(t, err)
	assert.Len(t, feeds, 2)
}

// TestStore_TheDueFeedsScanDrainsOldestFirst pins the ordering: the most
// overdue feed comes first, so a backlog after an outage drains oldest-first
// rather than in whatever order the database returns.
func TestStore_TheDueFeedsScanDrainsOldestFirst(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	recent := newTestFeed(t, store, user.Id, "https://recent.example.org/feed.xml")
	recent.NextCheckAt = time.Now().Add(-time.Minute)
	require.NoError(t, store.UpdateFeed(recent))

	oldest := newTestFeed(t, store, user.Id, "https://oldest.example.org/feed.xml")
	oldest.NextCheckAt = time.Now().Add(-2 * time.Hour)
	require.NoError(t, store.UpdateFeed(oldest))

	feeds, err := store.DueFeeds(time.Now(), 100, 0)
	require.NoError(t, err)
	require.Len(t, feeds, 2)

	assert.Equal(t, "https://oldest.example.org/feed.xml", feeds[0].FeedURL,
		"the most overdue feed must be polled first")
	assert.Equal(t, "https://recent.example.org/feed.xml", feeds[1].FeedURL)
}

// TestStore_ThePreferencesAreCreatedOnFirstRead pins that a reader who has
// never opened the settings page still gets upstream's installed defaults.
func TestStore_ThePreferencesAreCreatedOnFirstRead(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	prefs, err := store.UserPreferences(user.Id)
	require.NoError(t, err)

	assert.Equal(t, 100, prefs.EntriesPerPage)
	assert.Equal(t, "published_at", prefs.EntryOrder)
	assert.Equal(t, "asc", prefs.EntryDirection)
	assert.False(t, prefs.MarkReadOnView, "upstream's default is off")

	// A second read must return the SAME row rather than creating a second.
	again, err := store.UserPreferences(user.Id)
	require.NoError(t, err)
	assert.Equal(t, prefs.EntriesPerPage, again.EntriesPerPage)

	count, err := app.CountRecords(collectionUserPrefs, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count, "the preferences must be a single row per user")
}

// TestStore_ThePreferencesCannotGrantAdmin pins that the admin flag is
// PocketBase's and cannot be written through a preferences row.
func TestStore_ThePreferencesCannotGrantAdmin(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	prefs, err := store.UserPreferences(user.Id)
	require.NoError(t, err)

	// A caller sets IsAdmin on the model and saves.
	prefs.IsAdmin = true
	prefs.Theme = "dark_serif"
	require.NoError(t, store.UpdateUserPreferences(prefs))

	read, err := store.UserPreferences(user.Id)
	require.NoError(t, err)

	assert.Equal(t, "dark_serif", read.Theme, "a real preference must be saved")
	assert.False(t, read.IsAdmin, "IsAdmin must never be read back from a preferences row")
}

// TestStore_TheShareCodeIsMintedOnceAndIsUnguessable pins the share link's
// credential.
func TestStore_TheShareCodeIsMintedOnceAndIsUnguessable(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	entry := &model.Entry{UserID: user.Id, FeedID: feed.ID, Hash: "h1", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(entry))

	code, created, err := store.EntryShareCode(user.Id, entry.ID)
	require.NoError(t, err)
	assert.True(t, created)
	require.Len(t, code, shareCodeLength)

	// A second call returns the SAME code, so an existing link keeps working.
	again, createdAgain, err := store.EntryShareCode(user.Id, entry.ID)
	require.NoError(t, err)
	assert.False(t, createdAgain)
	assert.Equal(t, code, again)

	// The code is the credential: it reads the entry without a user id.
	shared, err := store.EntryByShareCode(code)
	require.NoError(t, err)
	assert.Equal(t, entry.ID, shared.ID)

	// Unsharing stops the link from working.
	require.NoError(t, store.UnshareEntry(user.Id, entry.ID))
	_, err = store.EntryByShareCode(code)
	assert.ErrorIs(t, err, ErrNotFound, "an unshared entry must not be readable by its old code")
}

// TestStore_AnotherUserCannotShareAnEntry pins that the share route's minting
// is scoped like every other write.
func TestStore_AnotherUserCannotShareAnEntry(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	owner := newTestUser(t, app, "owner")
	other := newTestUser(t, app, "other")
	feed := newTestFeed(t, store, owner.Id, "https://example.org/feed.xml")

	entry := &model.Entry{UserID: owner.Id, FeedID: feed.ID, Hash: "h1", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(entry))

	_, _, err := store.EntryShareCode(other.Id, entry.ID)
	assert.ErrorIs(t, err, ErrNotFound)
}

// TestStore_TheCountersTallyPerFeed pins the sidebar's numbers.
func TestStore_TheCountersTallyPerFeed(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	for _, hash := range []string{"h1", "h2", "h3"} {
		entry := &model.Entry{UserID: user.Id, FeedID: feed.ID, Hash: hash, Status: model.EntryStatusUnread}
		require.NoError(t, store.CreateEntry(entry))
	}

	entries, err := store.Entries(user.Id, model.EntryQuery{Limit: 10})
	require.NoError(t, err)
	require.Len(t, entries, 3)

	_, err = store.SetEntriesStatus(user.Id, []string{entries[0].ID}, model.EntryStatusRead)
	require.NoError(t, err)

	counters, err := store.FeedCounters(user.Id)
	require.NoError(t, err)

	assert.Equal(t, 1, counters.ReadCounters[feed.ID])
	assert.Equal(t, 2, counters.UnreadCounters[feed.ID])
}

// TestStore_TheIconIsSharedByHash pins upstream's favicon dedup: two feeds
// with the same icon bytes share ONE row.
func TestStore_TheIconIsSharedByHash(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	first := newTestFeed(t, store, user.Id, "https://one.example.org/feed.xml")
	second := newTestFeed(t, store, user.Id, "https://two.example.org/feed.xml")

	icon := &model.Icon{
		Hash:     "icon-hash",
		MimeType: "image/png",
		Content:  []byte{0x89, 'P', 'N', 'G'},
	}
	require.NoError(t, store.StoreFeedIcon(user.Id, first.ID, icon))

	sameIcon := &model.Icon{
		Hash:     "icon-hash",
		MimeType: "image/png",
		Content:  []byte{0x89, 'P', 'N', 'G'},
	}
	require.NoError(t, store.StoreFeedIcon(user.Id, second.ID, sameIcon))

	count, err := app.CountRecords(collectionIcons, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count, "the same icon hash must not create a second row")

	readFirst, err := store.FeedByID(user.Id, first.ID)
	require.NoError(t, err)
	readSecond, err := store.FeedByID(user.Id, second.ID)
	require.NoError(t, err)

	require.NotNil(t, readFirst.Icon)
	require.NotNil(t, readSecond.Icon)
	assert.Equal(t, readFirst.Icon.ID, readSecond.Icon.ID)
	assert.Equal(t, []byte{0x89, 'P', 'N', 'G'}, readFirst.Icon.Content)
}

// TestStore_TheCategoryIsRemovedWithItsFeeds pins the cascade.
//
// A feed cannot exist without a category, so removing one must take its feeds
// and their entries with it — otherwise the reader would have rows they can
// never reach again.
func TestStore_TheCategoryIsRemovedWithItsFeeds(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := &model.Entry{UserID: user.Id, FeedID: feed.ID, Hash: "h1", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(entry))

	require.NoError(t, store.RemoveCategory(user.Id, feed.Category.ID))

	_, err := store.FeedByID(user.Id, feed.ID)
	assert.ErrorIs(t, err, ErrNotFound, "the category's feeds must go with it")

	_, err = store.EntryByID(user.Id, entry.ID)
	assert.ErrorIs(t, err, ErrNotFound, "the feeds' entries must go with them")
}

// TestStore_TheFeedIsRemovedWithItsEntries pins the same cascade one level
// down, including the tombstones.
func TestStore_TheFeedIsRemovedWithItsEntries(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")
	entry := &model.Entry{UserID: user.Id, FeedID: feed.ID, Hash: "h1", Status: model.EntryStatusUnread}
	require.NoError(t, store.CreateEntry(entry))
	require.NoError(t, store.tombstone(user.Id, feed.ID, "h2"))

	require.NoError(t, store.RemoveFeed(user.Id, feed.ID))

	_, err := store.EntryByID(user.Id, entry.ID)
	assert.ErrorIs(t, err, ErrNotFound)

	tombstones, err := app.CountRecords(collectionTombstones, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(0), tombstones, "a removed feed's tombstones must go with it")
}
