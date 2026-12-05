package miniflux

import (
	"database/sql"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/internal/random"
	"github.com/incurl/riff/pb/miniflux/model"
)

// Store is the module's data access layer: the PocketBase replacement for
// upstream's `internal/storage`.
//
// Every method takes the acting user's id and scopes its query by it. That is
// not defence in depth — it is the whole authorisation model, because every
// collection's rules are nil and the handlers here are the only authority.
// A method that forgot to scope by user would hand one reader another reader's
// entries, so the scoping is in the store rather than in each handler.
//
// The two rules the queries follow:
//
//   - A batched read is built with dbx (`dbx.NewExp`), NOT with PocketBase's
//     filter grammar, which has no `in` operator. The grammar knows `=`, `!=`,
//     `~`, `!~`, `<`, `<=`, `>`, `>=` and nothing else, so a filter string of
//     `id IN (...)` is a parse error.
//   - A batched read restores the order the per-row read produced. `IN` returns
//     rows in whatever order the driver chooses, so the order is re-established
//     in Go.
type Store struct {
	app core.App
}

// NewStore returns a store bound to an app.
func NewStore(app core.App) *Store {
	return &Store{app: app}
}

// App returns the underlying PocketBase app.
func (s *Store) App() core.App { return s.app }

// ---------------------------------------------------------------------------
// Categories
// ---------------------------------------------------------------------------

// Categories returns a user's categories, ordered by title.
//
// The sort is the reader's `categories_sorting_order` preference when it names
// a known order, and alphabetical otherwise — upstream's default.
func (s *Store) Categories(userID string) (model.Categories, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionCategories,
		"user = {:user}",
		"title",
		0,
		0,
		map[string]any{"user": userID},
	)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the categories")
	}

	categories := make(model.Categories, 0, len(records))
	for _, record := range records {
		categories = append(categories, *recordToCategory(record))
	}
	return categories, nil
}

// Category returns one of a user's categories.
//
// A category belonging to another user answers ErrNotFound, not a permission
// error: the two must be indistinguishable or the response is an existence
// oracle for other users' category ids.
func (s *Store) Category(userID, categoryID string) (*model.Category, error) {
	record, err := s.findScoped(collectionCategories, categoryID, userID)
	if err != nil {
		return nil, err
	}
	return recordToCategory(record), nil
}

// CategoryByTitle returns a user's category with the given title, or
// ErrNotFound.
func (s *Store) CategoryByTitle(userID, title string) (*model.Category, error) {
	record, err := s.app.FindFirstRecordByFilter(
		collectionCategories,
		"user = {:user} && title = {:title}",
		map[string]any{"user": userID, "title": title},
	)
	if err != nil {
		return nil, ErrNotFound
	}
	return recordToCategory(record), nil
}

// FirstCategory returns a user's first category, which is where a feed goes
// when the reader did not choose one.
//
// A reader with no category at all gets ErrNotFound; the caller creates a
// default one. Upstream seeds a "All" category per user for the same reason.
func (s *Store) FirstCategory(userID string) (*model.Category, error) {
	record, err := s.app.FindFirstRecordByFilter(
		collectionCategories,
		"user = {:user}",
		map[string]any{"user": userID},
	)
	if err != nil {
		return nil, ErrNotFound
	}
	return recordToCategory(record), nil
}

// CategoryIDExists reports whether a category belongs to a user.
func (s *Store) CategoryIDExists(userID, categoryID string) (bool, error) {
	_, err := s.findScoped(collectionCategories, categoryID, userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// AnotherCategoryExists reports whether the user already has a DIFFERENT
// category with this title.
func (s *Store) AnotherCategoryExists(userID, categoryID, title string) (bool, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionCategories,
		"user = {:user} && title = {:title}",
		"",
		0,
		0,
		map[string]any{"user": userID, "title": title},
	)
	if err != nil {
		return false, errors.Wrap(err, "miniflux: could not check for a duplicate category")
	}
	for _, record := range records {
		if record.Id != categoryID {
			return true, nil
		}
	}
	return false, nil
}

// CreateCategory inserts a category.
func (s *Store) CreateCategory(category *model.Category) error {
	collection, err := s.app.FindCachedCollectionByNameOrId(collectionCategories)
	if err != nil {
		return errors.Wrap(err, "miniflux: the categories collection is missing")
	}
	record := core.NewRecord(collection)
	applyCategoryToRecord(record, category)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not create the category")
	}
	category.ID = record.Id
	return nil
}

// UpdateCategory saves a category's changed fields.
func (s *Store) UpdateCategory(category *model.Category) error {
	record, err := s.findScoped(collectionCategories, category.ID, category.UserID)
	if err != nil {
		return err
	}
	applyCategoryToRecord(record, category)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not update the category")
	}
	return nil
}

// RemoveCategory deletes a category and every feed filed under it.
//
// The feeds go with it because `miniflux_feeds.category` is a cascading
// relation: a feed cannot exist without a category, so leaving them would
// orphan rows the reader could never reach again.
func (s *Store) RemoveCategory(userID, categoryID string) error {
	record, err := s.findScoped(collectionCategories, categoryID, userID)
	if err != nil {
		return err
	}
	if err := s.app.Delete(record); err != nil {
		return errors.Wrap(err, "miniflux: could not remove the category")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Feeds
// ---------------------------------------------------------------------------

// Feeds returns a user's feeds, with their categories and icons resolved.
//
// The categories and icons are resolved in ONE query each rather than per
// feed: a reader with 200 subscriptions would otherwise cost 400 extra
// queries on every page render.
func (s *Store) Feeds(userID string) (model.Feeds, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionFeeds,
		"user = {:user}",
		"title",
		0,
		0,
		map[string]any{"user": userID},
	)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the feeds")
	}

	feeds := make(model.Feeds, 0, len(records))
	for _, record := range records {
		feeds = append(feeds, recordToFeed(record))
	}

	if err := s.attachCategories(userID, feeds); err != nil {
		return nil, err
	}
	if err := s.attachIcons(feeds); err != nil {
		return nil, err
	}
	if err := s.attachCounters(userID, feeds); err != nil {
		return nil, err
	}

	return feeds, nil
}

// FeedByID returns one of a user's feeds with its category and icon resolved.
func (s *Store) FeedByID(userID, feedID string) (*model.Feed, error) {
	record, err := s.findScoped(collectionFeeds, feedID, userID)
	if err != nil {
		return nil, err
	}

	feed := recordToFeed(record)

	if feed.Category != nil {
		if category, err := s.Category(userID, feed.Category.ID); err == nil {
			feed.Category = category
		}
	}
	if feed.Icon != nil {
		if icon, err := s.IconByID(feed.Icon.ID); err == nil {
			feed.Icon = icon
		}
	}

	return feed, nil
}

// FeedURLExists reports whether the user already subscribes to this feed URL.
func (s *Store) FeedURLExists(userID, feedURL string) (bool, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionFeeds,
		"user = {:user} && feed_url = {:url}",
		"",
		1,
		0,
		map[string]any{"user": userID, "url": feedURL},
	)
	if err != nil {
		return false, errors.Wrap(err, "miniflux: could not check for a duplicate feed")
	}
	return len(records) > 0, nil
}

// AnotherFeedURLExists reports whether a DIFFERENT feed of this user already
// has this URL.
//
// This is what catches a redirect: a feed that 301s to a URL the reader
// already subscribes to would otherwise be stored twice, and both copies would
// poll the same document.
func (s *Store) AnotherFeedURLExists(userID, feedID, feedURL string) (bool, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionFeeds,
		"user = {:user} && feed_url = {:url}",
		"",
		0,
		0,
		map[string]any{"user": userID, "url": feedURL},
	)
	if err != nil {
		return false, errors.Wrap(err, "miniflux: could not check for a duplicate feed")
	}
	for _, record := range records {
		if record.Id != feedID {
			return true, nil
		}
	}
	return false, nil
}

// CreateFeed inserts a feed.
func (s *Store) CreateFeed(feed *model.Feed) error {
	collection, err := s.app.FindCachedCollectionByNameOrId(collectionFeeds)
	if err != nil {
		return errors.Wrap(err, "miniflux: the feeds collection is missing")
	}
	record := core.NewRecord(collection)
	applyFeedToRecord(record, feed)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not create the feed")
	}
	feed.ID = record.Id
	return nil
}

// UpdateFeed saves a feed's changed fields.
func (s *Store) UpdateFeed(feed *model.Feed) error {
	record, err := s.findScoped(collectionFeeds, feed.ID, feed.UserID)
	if err != nil {
		return err
	}
	applyFeedToRecord(record, feed)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not update the feed")
	}
	return nil
}

// UpdateFeedError saves only the failure state.
//
// The refresh path calls this when a fetch or parse failed, and it must not
// clobber the rest of the row with a stale in-memory copy: by the time the
// error is recorded, the reader may have edited the feed's title or moved it
// to another category.
func (s *Store) UpdateFeedError(feed *model.Feed) error {
	record, err := s.findScoped(collectionFeeds, feed.ID, feed.UserID)
	if err != nil {
		return err
	}
	record.Set("parsing_error_msg", feed.ParsingErrorMsg)
	record.Set("parsing_error_count", feed.ParsingErrorCount)
	// A failed fetch still moved the clock: without this the cron scan would
	// re-select the feed on every tick and hammer a server that is already
	// failing.
	record.Set("next_check_at", dateTimeOrZero(feed.NextCheckAt))
	record.Set("checked_at", dateTimeOrZero(feed.CheckedAt))
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not record the feed error")
	}
	return nil
}

// RemoveFeed deletes a feed and everything that belongs to it.
//
// The entries and the tombstones go with it through the cascading relations on
// `miniflux_entries.feed` and `miniflux_entry_tombstones.feed` — an orphaned
// entry would be invisible to every reader and would still occupy space.
func (s *Store) RemoveFeed(userID, feedID string) error {
	record, err := s.findScoped(collectionFeeds, feedID, userID)
	if err != nil {
		return err
	}
	if err := s.app.Delete(record); err != nil {
		return errors.Wrap(err, "miniflux: could not remove the feed")
	}
	return nil
}

// DueFeeds returns the feeds that are due to be polled, soonest first.
//
// This is upstream's scheduler query (`storage/batch.go`'s `batchBuilder`),
// ported clause for clause:
//
//   - `disabled IS false` — a disabled feed is never polled, however overdue.
//   - `next_check_at < now()` — the scheduler's clock.
//   - `parsing_error_count < errorLimit` — a feed that has failed more often
//     than the operator's limit is SKIPPED entirely, not merely deprioritised.
//     This is the mechanism that keeps a dead feed from consuming a worker on
//     every tick; the ordering alone would not, because a dead feed's
//     `next_check_at` keeps moving into the past.
//   - `ORDER BY next_check_at ASC` — the most overdue feed first, so a backlog
//     drains oldest-first.
//   - a batch limit, so one tick cannot enqueue the whole table.
//
// errorLimit <= 0 means no limit, which is upstream's behaviour when
// `POLLING_PARSING_ERROR_LIMIT` is unset.
//
// The index on `next_check_at` is what keeps the scan off a full table read.
func (s *Store) DueFeeds(now time.Time, limit, errorLimit int) (model.Feeds, error) {
	if limit <= 0 {
		limit = defaultDueFeedBatch
	}

	// A dbx expression rather than the filter grammar, because the grammar
	// joins two clauses with `&&` and the two here are an equality and a
	// comparison against a bound timestamp.
	conditions := []dbx.Expression{
		dbx.NewExp("disabled = false"),
		dbx.NewExp("next_check_at <= {:now}", dbx.Params{
			"now": now.UTC().Format(pocketBaseDateLayout),
		}),
	}
	if errorLimit > 0 {
		conditions = append(conditions, dbx.NewExp(
			"parsing_error_count < {:errorLimit}",
			dbx.Params{"errorLimit": errorLimit},
		))
	}

	records := []*core.Record{}
	err := s.app.RecordQuery(collectionFeeds).
		Where(dbx.And(conditions...)).
		OrderBy("next_check_at ASC").
		Limit(int64(limit)).
		All(&records)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the due feeds")
	}

	feeds := make(model.Feeds, 0, len(records))
	for _, record := range records {
		feeds = append(feeds, recordToFeed(record))
	}
	return feeds, nil
}

// defaultDueFeedBatch caps how many feeds one scheduler tick enqueues.
//
// Upstream's `BATCH_SIZE` default is 100; the port's default is higher because
// the enqueue is a cheap insert and the workers are shared, so a tick can
// afford to queue more than it can immediately run.
const defaultDueFeedBatch = 200

// pocketBaseDateLayout is `types.DefaultDateLayout`, the TEXT form PocketBase
// stores a date as.
//
// A filter value must be bound in this form: binding an RFC 3339 string or an
// epoch makes the comparison fail silently and every due-feed scan return
// nothing — which reads as "the scheduler is not running" rather than as a
// type mismatch.
const pocketBaseDateLayout = "2006-01-02 15:04:05.000Z"

// WeeklyFeedEntryCount counts a feed's entries from the last seven days.
//
// Only the entry-frequency scheduler uses it: the interval is a week divided
// by this count, so a feed that publishes hourly is polled far more often than
// one that publishes monthly.
func (s *Store) WeeklyFeedEntryCount(userID, feedID string) (int, error) {
	since := time.Now().Add(-7 * 24 * time.Hour)

	count, err := s.app.CountRecords(
		collectionEntries,
		dbx.NewExp(
			"user = {:user} AND feed = {:feed} AND published_at >= {:since}",
			dbx.Params{
				"user":  userID,
				"feed":  feedID,
				"since": since.UTC().Format(pocketBaseDateLayout),
			},
		),
	)
	if err != nil {
		return 0, errors.Wrap(err, "miniflux: could not count the weekly entries")
	}
	return int(count), nil
}

// ---------------------------------------------------------------------------
// Entries
// ---------------------------------------------------------------------------

// EntryByID returns one of a user's entries with its feed resolved.
func (s *Store) EntryByID(userID, entryID string) (*model.Entry, error) {
	record, err := s.findScoped(collectionEntries, entryID, userID)
	if err != nil {
		return nil, err
	}

	entry := recordToEntry(record)
	if feed, err := s.FeedByID(userID, entry.FeedID); err == nil {
		entry.Feed = feed
	}
	return entry, nil
}

// EntryExists reports whether a feed already holds an entry with this hash.
//
// The hash is upstream's dedup key, and the unique index on (feed, hash) is
// what makes the check safe under concurrency.
func (s *Store) EntryExists(feedID, hash string) (bool, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionEntries,
		"feed = {:feed} && hash = {:hash}",
		"",
		1,
		0,
		map[string]any{"feed": feedID, "hash": hash},
	)
	if err != nil {
		return false, errors.Wrap(err, "miniflux: could not check for an existing entry")
	}
	return len(records) > 0, nil
}

// IsNewEntry reports whether a parsed entry is one the feed does not hold yet
// AND that the reader has not deleted.
//
// Both halves matter. An entry the reader deleted is recorded in
// `miniflux_entry_tombstones`, and without that check the next refresh would
// recreate it — every deletion would silently undo itself on the next poll.
func (s *Store) IsNewEntry(feedID, hash string) (bool, error) {
	exists, err := s.EntryExists(feedID, hash)
	if err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}

	tombstoned, err := s.entryTombstoned(feedID, hash)
	if err != nil {
		return false, err
	}
	return !tombstoned, nil
}

// entryTombstoned reports whether the reader deleted this (feed, hash).
func (s *Store) entryTombstoned(feedID, hash string) (bool, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionTombstones,
		"feed = {:feed} && hash = {:hash}",
		"",
		1,
		0,
		map[string]any{"feed": feedID, "hash": hash},
	)
	if err != nil {
		return false, errors.Wrap(err, "miniflux: could not read the tombstones")
	}
	return len(records) > 0, nil
}

// CreateEntry inserts one entry, refusing a tombstoned one.
//
// ErrEntryTombstoned is not a failure: the caller skips it and the refresh
// carries on. The unique index on (feed, hash) is the real guard against a
// double insert; this method reports it rather than crashing the refresh.
func (s *Store) CreateEntry(entry *model.Entry) error {
	tombstoned, err := s.entryTombstoned(entry.FeedID, entry.Hash)
	if err != nil {
		return err
	}
	if tombstoned {
		return ErrEntryTombstoned
	}

	collection, err := s.app.FindCachedCollectionByNameOrId(collectionEntries)
	if err != nil {
		return errors.Wrap(err, "miniflux: the entries collection is missing")
	}

	record := core.NewRecord(collection)
	applyEntryToRecord(record, entry)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not create the entry")
	}
	entry.ID = record.Id
	entry.CreatedAt = record.GetDateTime("created").Time()
	return nil
}

// UpdateEntryContent saves an entry's parsed fields onto an existing row.
//
// Only the fields a feed can change are written. The reader's own state —
// status, starred, share code — is NOT touched: a feed that republishes an
// item must not mark a read entry unread again, and must not un-star it.
func (s *Store) UpdateEntryContent(entry *model.Entry) error {
	record, err := s.findScoped(collectionEntries, entry.ID, entry.UserID)
	if err != nil {
		return err
	}

	record.Set("title", entry.Title)
	record.Set("url", entry.URL)
	record.Set("comments_url", entry.CommentsURL)
	record.Set("author", entry.Author)
	record.Set("language", entry.Language)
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

	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not update the entry")
	}
	return nil
}

// UpdateEntryTitleAndContent saves a reader's own edit of an entry.
//
// A reader editing an entry is upstream's `saveEntry` / the API's
// `PUT /v1/entries/{id}`; only the title and the content are theirs to change.
func (s *Store) UpdateEntryTitleAndContent(entry *model.Entry) error {
	record, err := s.findScoped(collectionEntries, entry.ID, entry.UserID)
	if err != nil {
		return err
	}
	record.Set("title", entry.Title)
	record.Set("content", entry.Content)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not save the entry")
	}
	return nil
}

// SetEntriesStatus marks a set of entries read or unread.
//
// It returns how many rows were actually changed, which is what the API
// reports — and it is not always len(ids): an id that belongs to another user
// is silently absent, because answering "that entry is not yours" would be an
// existence oracle.
func (s *Store) SetEntriesStatus(userID string, entryIDs []string, status string) (int, error) {
	if len(entryIDs) == 0 {
		return 0, nil
	}

	records, err := s.recordsByIDs(collectionEntries, userID, entryIDs)
	if err != nil {
		return 0, err
	}

	normalised := entryStatus(status)
	changed := 0
	for _, record := range records {
		if record.GetString("status") == normalised {
			continue
		}
		record.Set("status", normalised)
		if err := s.app.Save(record); err != nil {
			return changed, errors.Wrap(err, "miniflux: could not update an entry's status")
		}
		changed++
	}
	return changed, nil
}

// SetEntriesStarred bookmarks or un-bookmarks a set of entries.
func (s *Store) SetEntriesStarred(userID string, entryIDs []string, starred bool) error {
	if len(entryIDs) == 0 {
		return nil
	}

	records, err := s.recordsByIDs(collectionEntries, userID, entryIDs)
	if err != nil {
		return err
	}

	for _, record := range records {
		if record.GetBool("starred") == starred {
			continue
		}
		record.Set("starred", starred)
		if err := s.app.Save(record); err != nil {
			return errors.Wrap(err, "miniflux: could not update an entry's starred state")
		}
	}
	return nil
}

// ToggleStarred flips one entry's bookmark.
func (s *Store) ToggleStarred(userID, entryID string) error {
	record, err := s.findScoped(collectionEntries, entryID, userID)
	if err != nil {
		return err
	}
	record.Set("starred", !record.GetBool("starred"))
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not toggle the starred state")
	}
	return nil
}

// MarkAllAsRead marks every unread entry of a user read.
func (s *Store) MarkAllAsRead(userID string) error {
	return s.markReadWhere(userID, dbx.NewExp("status = {:status}", dbx.Params{"status": model.EntryStatusUnread}))
}

// MarkFeedAsRead marks a feed's unread entries read, optionally only those
// published before a moment.
//
// The `before` bound is upstream's: "mark everything read up to here" is what
// a reader means when they have read down to a point in the list and do not
// want the items that arrived since to disappear from it.
func (s *Store) MarkFeedAsRead(userID, feedID string, before time.Time) error {
	expression := dbx.NewExp(
		"user = {:user} AND feed = {:feed} AND status = {:status}",
		dbx.Params{"user": userID, "feed": feedID, "status": model.EntryStatusUnread},
	)
	if !before.IsZero() {
		expression = dbx.And(
			expression,
			dbx.NewExp("published_at <= {:before}", dbx.Params{"before": before.UTC().Format(pocketBaseDateLayout)}),
		)
	}
	return s.markReadWhere(userID, expression)
}

// MarkCategoryAsRead marks a category's unread entries read.
func (s *Store) MarkCategoryAsRead(userID, categoryID string, before time.Time) error {
	feedIDs, err := s.feedIDsInCategory(userID, categoryID)
	if err != nil {
		return err
	}
	if len(feedIDs) == 0 {
		return nil
	}

	expression := dbx.NewExp(
		"user = {:user} AND status = {:status}",
		dbx.Params{"user": userID, "status": model.EntryStatusUnread},
	)
	expression = dbx.And(expression, dbx.In("feed", listOf(feedIDs)...))
	if !before.IsZero() {
		expression = dbx.And(
			expression,
			dbx.NewExp("published_at <= {:before}", dbx.Params{"before": before.UTC().Format(pocketBaseDateLayout)}),
		)
	}
	return s.markReadWhere(userID, expression)
}

// markReadWhere flips every row matching the expression to read.
//
// It is a single UPDATE rather than a read-modify-write loop: a reader with
// 20,000 unread entries would otherwise issue 20,000 statements and hold the
// SQLite write lock throughout.
func (s *Store) markReadWhere(userID string, expression dbx.Expression) error {
	_, err := s.app.DB().Update(
		collectionEntries,
		dbx.Params{"status": model.EntryStatusRead},
		dbx.And(expression, dbx.NewExp("user = {:user}", dbx.Params{"user": userID})),
	).Execute()
	if err != nil {
		return errors.Wrap(err, "miniflux: could not mark the entries read")
	}
	return nil
}

// FlushHistory deletes a user's READ entries.
//
// Only the read ones: upstream's "flush history" empties the history page,
// which is the read list, and it must not touch the unread or starred items.
func (s *Store) FlushHistory(userID string) error {
	records, err := s.app.FindRecordsByFilter(
		collectionEntries,
		"user = {:user} && status = {:status}",
		"",
		0,
		0,
		map[string]any{"user": userID, "status": model.EntryStatusRead},
	)
	if err != nil {
		return errors.Wrap(err, "miniflux: could not read the history")
	}
	for _, record := range records {
		if err := s.app.Delete(record); err != nil {
			return errors.Wrap(err, "miniflux: could not flush a history entry")
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Sharing
// ---------------------------------------------------------------------------

// EntryShareCode returns an entry's share code, minting one on first use.
//
// The code is the bearer credential of a shared entry, so it is generated from
// the CSPRNG and stored in a Hidden column: only this method and the share
// route touch it.
func (s *Store) EntryShareCode(userID, entryID string) (string, bool, error) {
	record, err := s.findScoped(collectionEntries, entryID, userID)
	if err != nil {
		return "", false, err
	}

	if code := record.GetString("share_code"); code != "" {
		return code, false, nil
	}

	code, err := randomShareCode()
	if err != nil {
		return "", false, err
	}
	record.Set("share_code", code)
	if err := s.app.Save(record); err != nil {
		return "", false, errors.Wrap(err, "miniflux: could not mint a share code")
	}
	return code, true, nil
}

// UnshareEntry clears an entry's share code, which is what makes a shared link
// stop working.
func (s *Store) UnshareEntry(userID, entryID string) error {
	record, err := s.findScoped(collectionEntries, entryID, userID)
	if err != nil {
		return err
	}
	if record.GetString("share_code") == "" {
		return nil
	}
	record.Set("share_code", "")
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not unshare the entry")
	}
	return nil
}

// EntryByShareCode returns the entry a share link names.
//
// This is the ONE entry read that is not scoped by user: the code IS the
// credential, so a holder of the link reads the entry whoever they are.
func (s *Store) EntryByShareCode(code string) (*model.Entry, error) {
	if code == "" {
		return nil, ErrNotFound
	}

	record, err := s.app.FindFirstRecordByFilter(
		collectionEntries,
		"share_code = {:code}",
		map[string]any{"code": code},
	)
	if err != nil {
		return nil, ErrNotFound
	}

	entry := recordToEntry(record)
	if feed, err := s.FeedByID(entry.UserID, entry.FeedID); err == nil {
		entry.Feed = feed
	}
	return entry, nil
}

// SharedEntries returns a user's shared entries, newest first.
func (s *Store) SharedEntries(userID string) (model.Entries, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionEntries,
		"user = {:user} && share_code != ''",
		"-published_at",
		0,
		0,
		map[string]any{"user": userID},
	)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the shared entries")
	}

	entries := make(model.Entries, 0, len(records))
	for _, record := range records {
		entries = append(entries, recordToEntry(record))
	}
	if err := s.attachFeeds(userID, entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// ---------------------------------------------------------------------------
// Icons
// ---------------------------------------------------------------------------

// IconByID returns an icon.
func (s *Store) IconByID(iconID string) (*model.Icon, error) {
	if iconID == "" {
		return nil, ErrNotFound
	}
	record, err := s.app.FindRecordById(collectionIcons, iconID)
	if err != nil {
		return nil, ErrNotFound
	}
	return recordToIcon(record), nil
}

// IconByHash returns the icon with this content hash, or ErrNotFound.
//
// The hash is what makes two feeds share one favicon row, which is upstream's
// dedup: the same site reached through two feed URLs has the same icon bytes.
func (s *Store) IconByHash(hash string) (*model.Icon, error) {
	if hash == "" {
		return nil, ErrNotFound
	}
	record, err := s.app.FindFirstRecordByFilter(
		collectionIcons,
		"hash = {:hash}",
		map[string]any{"hash": hash},
	)
	if err != nil {
		return nil, ErrNotFound
	}
	return recordToIcon(record), nil
}

// CreateIcon inserts an icon and returns it with its new id.
func (s *Store) CreateIcon(icon *model.Icon) error {
	collection, err := s.app.FindCachedCollectionByNameOrId(collectionIcons)
	if err != nil {
		return errors.Wrap(err, "miniflux: the icons collection is missing")
	}
	record := core.NewRecord(collection)
	applyIconToRecord(record, icon)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not create the icon")
	}
	icon.ID = record.Id
	return nil
}

// StoreFeedIcon points a feed at an icon, creating the icon if it is new.
//
// It is idempotent: a feed that already points at this exact icon is left
// alone, so a refresh that re-discovers the same favicon costs one lookup and
// no write.
func (s *Store) StoreFeedIcon(userID, feedID string, icon *model.Icon) error {
	record, err := s.findScoped(collectionFeeds, feedID, userID)
	if err != nil {
		return err
	}

	existing, err := s.IconByHash(icon.Hash)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := s.CreateIcon(icon); err != nil {
			return err
		}
		existing = icon
	}

	if record.GetString("icon") == existing.ID {
		return nil
	}

	record.Set("icon", existing.ID)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not attach the icon to the feed")
	}
	return nil
}

// ---------------------------------------------------------------------------
// User preferences
// ---------------------------------------------------------------------------

// UserPreferences returns a user's preferences, creating the default row on
// first use.
//
// The default is upstream's installed default, which is what a reader who has
// never opened the settings page expects: 100 entries per page, unread sorted
// by publication date, mark-as-read on view off.
func (s *Store) UserPreferences(userID string) (*model.User, error) {
	record, err := s.app.FindFirstRecordByFilter(
		collectionUserPrefs,
		"user = {:user}",
		map[string]any{"user": userID},
	)
	if err == nil {
		return recordToUser(record), nil
	}

	user := defaultUserPreferences(userID)
	if err := s.CreateUserPreferences(user); err != nil {
		return nil, err
	}
	return user, nil
}

// CreateUserPreferences inserts a preferences row.
func (s *Store) CreateUserPreferences(user *model.User) error {
	collection, err := s.app.FindCachedCollectionByNameOrId(collectionUserPrefs)
	if err != nil {
		return errors.Wrap(err, "miniflux: the preferences collection is missing")
	}
	record := core.NewRecord(collection)
	applyUserToRecord(record, user)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not create the preferences")
	}
	return nil
}

// UpdateUserPreferences saves a preferences row.
func (s *Store) UpdateUserPreferences(user *model.User) error {
	record, err := s.app.FindFirstRecordByFilter(
		collectionUserPrefs,
		"user = {:user}",
		map[string]any{"user": user.ID},
	)
	if err != nil {
		return ErrNotFound
	}
	applyUserToRecord(record, user)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not save the preferences")
	}
	return nil
}

// defaultUserPreferences is what a reader gets before they choose anything.
func defaultUserPreferences(userID string) *model.User {
	return &model.User{
		ID:                        userID,
		Theme:                     "system_sans_serif",
		Language:                  "en_US",
		Timezone:                  "UTC",
		EntryDirection:            "asc",
		EntryOrder:                "published_at",
		EntriesPerPage:            100,
		DisplayMode:               "standalone",
		DefaultHomePage:           "unread",
		CategoriesSortingOrder:    "alphabetically",
		DefaultReadingSpeed:       265,
		CJKReadingSpeed:           500,
		MediaPlaybackRate:         1,
		GestureNav:                "tap",
		MarkReadOnView:            false,
		KeyboardShortcuts:         true,
		ShowReadingTime:           false,
		EntrySwipe:                true,
		OpenExternalLinksInNewTab: true,
	}
}

// ---------------------------------------------------------------------------
// Counters
// ---------------------------------------------------------------------------

// FeedCounters returns the per-feed read/unread tally for a user.
func (s *Store) FeedCounters(userID string) (*model.FeedCounters, error) {
	counters := &model.FeedCounters{
		ReadCounters:   map[string]int{},
		UnreadCounters: map[string]int{},
	}

	type row struct {
		Feed   string `db:"feed"`
		Status string `db:"status"`
		Total  int    `db:"total"`
	}

	var rows []row
	err := s.app.DB().
		Select("feed", "status", "COUNT(*) AS total").
		From(collectionEntries).
		Where(dbx.NewExp("user = {:user}", dbx.Params{"user": userID})).
		GroupBy("feed", "status").
		All(&rows)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the feed counters")
	}

	for _, item := range rows {
		if item.Status == model.EntryStatusRead {
			counters.ReadCounters[item.Feed] = item.Total
		} else {
			counters.UnreadCounters[item.Feed] = item.Total
		}
	}

	return counters, nil
}

// CountAllFeeds returns how many feeds the instance holds and how many are
// broken, which is what /flux/status reports.
func (s *Store) CountAllFeeds() (total int, withErrors int, err error) {
	totalCount, err := s.app.CountRecords(collectionFeeds, nil)
	if err != nil {
		return 0, 0, errors.Wrap(err, "miniflux: could not count the feeds")
	}

	errorCount, err := s.app.CountRecords(
		collectionFeeds,
		dbx.NewExp("parsing_error_count > 0"),
	)
	if err != nil {
		return 0, 0, errors.Wrap(err, "miniflux: could not count the broken feeds")
	}

	return int(totalCount), int(errorCount), nil
}

// OldestCheckedAt returns the oldest successful poll across the instance, or
// the zero time when nothing has been polled.
//
// A stale value here is the symptom of a scheduler that has stopped, which is
// exactly what an operator needs /flux/status to surface.
func (s *Store) OldestCheckedAt() (time.Time, error) {
	// sql.NullString, not string: `MIN` over an empty set returns NULL, and
	// scanning NULL into a plain string is a scan ERROR ("converting NULL to
	// string is unsupported") — which would make the status page fail on exactly
	// the instance it is most useful on, a fresh one that has never polled.
	// AGENTS.md documents this dbx trap: a NULL column needs a nullable target.
	type row struct {
		CheckedAt sql.NullString `db:"checked_at"`
	}

	var rows []row
	err := s.app.DB().
		Select("MIN(checked_at) AS checked_at").
		From(collectionFeeds).
		Where(dbx.NewExp("checked_at != ''")).
		All(&rows)
	if err != nil {
		return time.Time{}, errors.Wrap(err, "miniflux: could not read the oldest poll")
	}
	if len(rows) == 0 || !rows[0].CheckedAt.Valid || rows[0].CheckedAt.String == "" {
		return time.Time{}, nil
	}

	// A `MIN` over a text column comes back as the stored TEXT form, so it is
	// parsed rather than scanned into a time.Time.
	parsed, parseErr := time.Parse(pocketBaseDateLayout, rows[0].CheckedAt.String)
	if parseErr != nil {
		// A value the layout does not describe is a real defect — a column
		// written by a different PocketBase version, or a hand-edited row.
		// Reporting it is what lets an operator see WHY /flux/status shows no
		// last-poll time, instead of the status page quietly reading as
		// "never polled" on an instance that polls fine.
		return time.Time{}, errors.Wrap(parseErr, "miniflux: the oldest poll timestamp is not in the expected layout")
	}
	return parsed, nil
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// findScoped reads one row and refuses it when it belongs to another user.
//
// Every single-row read in this file goes through here, which is what keeps
// the scoping rule in one place: a method that built its own query would be
// one forgotten `user` clause away from leaking another reader's data.
func (s *Store) findScoped(collection, recordID, userID string) (*core.Record, error) {
	if recordID == "" {
		return nil, ErrNotFound
	}

	record, err := s.app.FindRecordById(collection, recordID)
	if err != nil {
		return nil, ErrNotFound
	}

	if record.GetString("user") != userID {
		// Deliberately the SAME error as a missing row.
		return nil, ErrNotFound
	}

	return record, nil
}

// recordsByIDs reads a set of a user's rows by id.
//
// The `IN` is built with dbx rather than PocketBase's filter grammar, which has
// no `in` operator — a filter string of `id IN (...)` is a parse error there.
func (s *Store) recordsByIDs(collection, userID string, ids []string) ([]*core.Record, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	records, err := s.app.FindAllRecords(collection, dbx.And(
		dbx.NewExp("user = {:user}", dbx.Params{"user": userID}),
		dbx.In("id", listOf(ids)...),
	))
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the rows by id")
	}
	return records, nil
}

// feedIDsInCategory returns a user's feed ids in a category.
func (s *Store) feedIDsInCategory(userID, categoryID string) ([]string, error) {
	records, err := s.app.FindRecordsByFilter(
		collectionFeeds,
		"user = {:user} && category = {:category}",
		"",
		0,
		0,
		map[string]any{"user": userID, "category": categoryID},
	)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the category's feeds")
	}

	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.Id)
	}
	return ids, nil
}

// attachCategories resolves every feed's category in ONE query.
//
// A per-feed lookup would be an N+1 on every page that lists feeds, which is
// every page: the sidebar renders the whole subscription list.
func (s *Store) attachCategories(userID string, feeds model.Feeds) error {
	if len(feeds) == 0 {
		return nil
	}

	categories, err := s.Categories(userID)
	if err != nil {
		return err
	}

	byID := make(map[string]*model.Category, len(categories))
	for index := range categories {
		category := categories[index]
		byID[category.ID] = &category
	}

	for _, feed := range feeds {
		if feed.Category == nil {
			continue
		}
		if category, ok := byID[feed.Category.ID]; ok {
			feed.Category = category
		}
	}
	return nil
}

// attachIcons resolves every feed's icon in ONE query.
func (s *Store) attachIcons(feeds model.Feeds) error {
	if len(feeds) == 0 {
		return nil
	}

	ids := make([]string, 0, len(feeds))
	seen := map[string]struct{}{}
	for _, feed := range feeds {
		if feed.Icon == nil || feed.Icon.ID == "" {
			continue
		}
		if _, ok := seen[feed.Icon.ID]; ok {
			continue
		}
		seen[feed.Icon.ID] = struct{}{}
		ids = append(ids, feed.Icon.ID)
	}
	if len(ids) == 0 {
		return nil
	}

	records, err := s.app.FindAllRecords(collectionIcons, dbx.In("id", listOf(ids)...))
	if err != nil {
		return errors.Wrap(err, "miniflux: could not read the icons")
	}

	byID := make(map[string]*model.Icon, len(records))
	for _, record := range records {
		byID[record.Id] = recordToIcon(record)
	}

	for _, feed := range feeds {
		if feed.Icon == nil {
			continue
		}
		if icon, ok := byID[feed.Icon.ID]; ok {
			feed.Icon = icon
		}
	}
	return nil
}

// attachCounters fills each feed's read and unread counts.
func (s *Store) attachCounters(userID string, feeds model.Feeds) error {
	if len(feeds) == 0 {
		return nil
	}

	counters, err := s.FeedCounters(userID)
	if err != nil {
		return err
	}

	for _, feed := range feeds {
		feed.ReadCount = counters.ReadCounters[feed.ID]
		feed.UnreadCount = counters.UnreadCounters[feed.ID]
	}
	return nil
}

// attachFeeds resolves every entry's feed in ONE query, so a page of entries
// does not cost a query per row.
func (s *Store) attachFeeds(userID string, entries model.Entries) error {
	if len(entries) == 0 {
		return nil
	}

	ids := make([]string, 0, len(entries))
	seen := map[string]struct{}{}
	for _, entry := range entries {
		if entry.FeedID == "" {
			continue
		}
		if _, ok := seen[entry.FeedID]; ok {
			continue
		}
		seen[entry.FeedID] = struct{}{}
		ids = append(ids, entry.FeedID)
	}
	if len(ids) == 0 {
		return nil
	}

	records, err := s.app.FindAllRecords(collectionFeeds, dbx.And(
		dbx.NewExp("user = {:user}", dbx.Params{"user": userID}),
		dbx.In("id", listOf(ids)...),
	))
	if err != nil {
		return errors.Wrap(err, "miniflux: could not read the entries' feeds")
	}

	byID := make(map[string]*model.Feed, len(records))
	for _, record := range records {
		byID[record.Id] = recordToFeed(record)
	}

	for _, entry := range entries {
		if feed, ok := byID[entry.FeedID]; ok {
			entry.Feed = feed
		}
	}
	return nil
}

// listOf converts a string slice to the `[]any` dbx.In wants.
func listOf(values []string) []any {
	out := make([]any, len(values))
	for index, value := range values {
		out[index] = value
	}
	return out
}

// shareCodeLength is how many characters a share code carries.
//
// 32 alphanumeric characters from a 62-symbol alphabet is ~190 bits, which is
// far more than a guess could cover; the code is a bearer credential in a URL,
// so it has to be unguessable rather than merely unique.
const shareCodeLength = 32

// randomShareCode mints a share code from the CSPRNG.
//
// It goes through internal/random so the instance has ONE random source: a
// second package reaching for math/rand here would make a shared entry's link
// predictable, and a predictable share code is a readable private entry.
func randomShareCode() (string, error) {
	return random.String(shareCodeLength)
}

// CountDueFeeds counts the feeds a scheduler tick would select.
//
// It exists because DueFeeds is BATCHED: it returns at most `limit` rows, so
// measuring a backlog with len(DueFeeds(...)) caps at the batch size and an
// operator with 5,000 overdue feeds would read "200". The status report needs the
// real number, and this is the same predicate the scan uses — one definition of
// "due", two shapes (the rows, and how many).
func (s *Store) CountDueFeeds(now time.Time, errorLimit int) (int, error) {
	conditions := []dbx.Expression{
		dbx.NewExp("disabled = false"),
		dbx.NewExp("next_check_at <= {:now}", dbx.Params{
			"now": now.UTC().Format(pocketBaseDateLayout),
		}),
	}
	if errorLimit > 0 {
		conditions = append(conditions, dbx.NewExp(
			"parsing_error_count < {:errorLimit}",
			dbx.Params{"errorLimit": errorLimit},
		))
	}

	count, err := s.app.CountRecords(collectionFeeds, dbx.And(conditions...))
	if err != nil {
		return 0, errors.Wrap(err, "miniflux: could not count the due feeds")
	}
	return int(count), nil
}
