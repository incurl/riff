package miniflux

import (
	"github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/handler"
	"github.com/incurl/riff/pb/miniflux/reader/icon"
	"github.com/incurl/riff/pb/miniflux/reader/opml"
	"github.com/incurl/riff/pb/miniflux/reader/processor"
	"github.com/incurl/riff/pb/miniflux/validator"
)

// refreshStore adapts the Store to the interfaces the reader packages declare.
//
// # Why a separate type
//
// The readers each declare the narrow slice they need, and those slices are
// shaped by what a feed refresh wants — several of them take a bool where the
// store returns (bool, error), because a refresh that cannot read a row has
// nothing useful to do with the distinction. The Store's own public methods are
// the opposite: they return the error, because a handler must not treat a
// database failure as "not found".
//
// Both shapes are right for their caller, so neither is bent to match the other:
// this type is where they meet. A reader therefore never imports the store, and
// a handler never gets a bool where it needs an error.
//
// # Why one type rather than five
//
// The five reader interfaces overlap heavily (`UserByID`, `FeedURLExists`,
// `IsNewEntry` and `GetReadTime` recur), so five adapters would be five copies
// of the same translation. One type that satisfies all of them keeps the
// translation in one place — and the compile-time assertions below are what make
// a change to any reader's contract fail here instead of at a call site deep in
// a refresh.
type refreshStore struct {
	store *Store
}

// newRefreshStore adapts a store for the reader packages.
func newRefreshStore(store *Store) *refreshStore {
	return &refreshStore{store: store}
}

// Compile-time proof that the adapter satisfies every reader contract.
var (
	_ handler.Store   = (*refreshStore)(nil)
	_ processor.Store = (*refreshStore)(nil)
	_ icon.Store      = (*refreshStore)(nil)
	_ opml.Store      = (*refreshStore)(nil)
	_ validator.Store = (*refreshStore)(nil)
)

// ---------------------------------------------------------------------------
// Shared by several readers
// ---------------------------------------------------------------------------

// UserByID returns a reader's preferences.
//
// It satisfies both handler.Store and processor.Store, which agree on the
// signature: an error, not a nil-means-missing convention.
func (a *refreshStore) UserByID(userID string) (*model.User, error) {
	return a.store.UserPreferences(userID)
}

// FeedURLExists reports whether the user already subscribes to this URL.
//
// The readers want a bare bool. A read failure answers FALSE, and that is
// deliberate rather than lazy: reporting "already subscribed" on a failed read
// would refuse a subscription for a reason that is not true, while answering
// false merely proceeds — and the unique index on (user, feed_url) is the real
// guarantee if it was in fact a duplicate. The error survives in the handler's
// own path, which uses the store's method directly.
func (a *refreshStore) FeedURLExists(userID, feedURL string) bool {
	exists, err := a.store.FeedURLExists(userID, feedURL)
	if err != nil {
		return false
	}
	return exists
}

// AnotherFeedURLExists reports whether a DIFFERENT feed of this user already
// has this URL.
func (a *refreshStore) AnotherFeedURLExists(userID, feedID, feedURL string) bool {
	exists, err := a.store.AnotherFeedURLExists(userID, feedID, feedURL)
	if err != nil {
		return false
	}
	return exists
}

// CategoryIDExists reports whether the category belongs to the user.
func (a *refreshStore) CategoryIDExists(userID, categoryID string) (bool, error) {
	return a.store.CategoryIDExists(userID, categoryID)
}

// AnotherCategoryExists reports whether the user holds a DIFFERENT category with
// this title.
func (a *refreshStore) AnotherCategoryExists(userID, categoryID, title string) bool {
	exists, err := a.store.AnotherCategoryExists(userID, categoryID, title)
	if err != nil {
		return false
	}
	return exists
}

// CategoryTitleExists reports whether the user already holds a category with
// this title.
func (a *refreshStore) CategoryTitleExists(userID, title string) bool {
	_, err := a.store.CategoryByTitle(userID, title)
	return err == nil
}

// ---------------------------------------------------------------------------
// handler.Store
// ---------------------------------------------------------------------------

// FeedByID returns one of a user's feeds.
func (a *refreshStore) FeedByID(userID, feedID string) (*model.Feed, error) {
	return a.store.FeedByID(userID, feedID)
}

// WeeklyFeedEntryCount counts a feed's entries from the last seven days.
func (a *refreshStore) WeeklyFeedEntryCount(userID, feedID string) (int, error) {
	return a.store.WeeklyFeedEntryCount(userID, feedID)
}

// CreateFeed inserts a feed.
func (a *refreshStore) CreateFeed(feed *model.Feed) error {
	return a.store.CreateFeed(feed)
}

// UpdateFeed saves a feed's changed fields.
func (a *refreshStore) UpdateFeed(feed *model.Feed) error {
	return a.store.UpdateFeed(feed)
}

// UpdateFeedError saves only the failure state.
func (a *refreshStore) UpdateFeedError(feed *model.Feed) error {
	return a.store.UpdateFeedError(feed)
}

// RefreshFeedEntries writes a refresh's entries and returns the ones that were
// NEW.
//
// This is the dedup path, and it is where the (feed, hash) unique index does its
// work: an entry that already exists is left alone, or updated when the caller
// asked for it, and a TOMBSTONED one is skipped rather than recreated — that is
// the difference between "the reader deleted it" and "the feed republished it".
//
// The entries are written one at a time, in the order the parser produced them.
// A batch insert would be faster, but the tombstone check and the per-entry
// error are both per-row facts, and a refresh is not a hot path: it runs once
// per feed per interval on a background worker.
func (a *refreshStore) RefreshFeedEntries(userID, feedID string, entries model.Entries, updateExistingEntries bool) (model.Entries, error) {
	newEntries := make(model.Entries, 0, len(entries))

	for _, entry := range entries {
		entry.UserID = userID
		entry.FeedID = feedID

		existing, err := a.entryByFeedAndHash(feedID, entry.Hash)
		if err != nil {
			return newEntries, err
		}

		if existing != nil {
			if !updateExistingEntries {
				// The feed asked not to be updated, or it is a crawler feed
				// whose existing entries were already scraped. Either way the
				// row keeps whatever the reader last saw.
				continue
			}
			// Carry the READER'S state across the update: a feed that
			// republishes an item must not un-read or un-star it, and must not
			// break an existing share link.
			entry.ID = existing.ID
			entry.Status = existing.Status
			entry.Starred = existing.Starred
			entry.ShareCode = existing.ShareCode
			if err := a.store.UpdateEntryContent(entry); err != nil {
				return newEntries, err
			}
			continue
		}

		if err := a.store.CreateEntry(entry); err != nil {
			if errors.Is(err, ErrEntryTombstoned) {
				// The reader deleted it on purpose; do not bring it back.
				continue
			}
			return newEntries, err
		}
		newEntries = append(newEntries, entry)
	}

	return newEntries, nil
}

// StoreFeedIcon points a feed at an icon.
func (a *refreshStore) StoreFeedIcon(userID, feedID string, icon *model.Icon) error {
	return a.store.StoreFeedIcon(userID, feedID, icon)
}

// HasFeedIcon reports whether a feed already has an icon.
func (a *refreshStore) HasFeedIcon(feedID string) bool {
	record, err := a.store.app.FindRecordById(collectionFeeds, feedID)
	if err != nil {
		return false
	}
	return record.GetString("icon") != ""
}

// GetReadTime returns an already-stored entry's reading time.
//
// The processor asks this so an existing entry is not re-fetched for a watch
// time. A missing entry answers 0, which the caller reads as "no estimate yet"
// — the same answer it gives for an entry whose content has no words.
func (a *refreshStore) GetReadTime(feedID, hash string) int {
	entry, err := a.entryByFeedAndHash(feedID, hash)
	if err != nil || entry == nil {
		return 0
	}
	return entry.ReadingTime
}

// IsNewEntry reports whether a parsed entry is one the feed does not hold yet
// AND that the reader has not deleted.
func (a *refreshStore) IsNewEntry(feedID, hash string) (bool, error) {
	return a.store.IsNewEntry(feedID, hash)
}

// ---------------------------------------------------------------------------
// opml.Store
// ---------------------------------------------------------------------------

// Feeds returns a user's feeds with their categories resolved.
func (a *refreshStore) Feeds(userID string) (model.Feeds, error) {
	return a.store.Feeds(userID)
}

// FirstCategory returns a user's first category.
func (a *refreshStore) FirstCategory(userID string) (*model.Category, error) {
	return a.store.FirstCategory(userID)
}

// CategoryByTitle returns a user's category by title.
func (a *refreshStore) CategoryByTitle(userID, title string) (*model.Category, error) {
	return a.store.CategoryByTitle(userID, title)
}

// CreateCategory inserts a category.
func (a *refreshStore) CreateCategory(category *model.Category) error {
	return a.store.CreateCategory(category)
}

// ---------------------------------------------------------------------------
// Internal
// ---------------------------------------------------------------------------

// entryByFeedAndHash returns the entry a feed already holds under this hash, or
// nil.
//
// It is a single-row lookup rather than a filter through the collection API
// because the (feed, hash) unique index makes it one, and a refresh calls it
// once per parsed entry — which on a large feed is the difference between one
// query and one per item.
func (a *refreshStore) entryByFeedAndHash(feedID, hash string) (*model.Entry, error) {
	records, err := a.store.app.FindRecordsByFilter(
		collectionEntries,
		"feed = {:feed} && hash = {:hash}",
		"",
		1,
		0,
		map[string]any{"feed": feedID, "hash": hash},
	)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not look up the entry by hash")
	}
	if len(records) == 0 {
		return nil, nil
	}
	return recordToEntry(records[0]), nil
}
