package miniflux

import (
	"time"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/ui"
)

// uiStore adapts the Store to the web UI's contract.
//
// The Store's own methods take and return errors where the UI takes a bare bool,
// because a handler must not treat a database failure as "not found" while a page
// has nothing useful to do with the distinction. Both shapes are right for their
// caller, so neither was bent to match the other: this is where they meet.
type uiStore struct {
	store *Store
}

// Compile-time proof that the adapter satisfies the UI's contract. A change to
// any page's data needs fails here rather than at a render site.
var _ ui.Store = (*uiStore)(nil)

// UserByID returns a reader's preferences.
func (a *uiStore) UserByID(userID string) (*model.User, error) {
	return a.store.UserPreferences(userID)
}

// UpdateUserPreferences saves a reader's preferences.
func (a *uiStore) UpdateUserPreferences(user *model.User) error {
	return a.store.UpdateUserPreferences(user)
}

// Entries returns the entries a query selects.
func (a *uiStore) Entries(userID string, query model.EntryQuery) (model.Entries, error) {
	return a.store.Entries(userID, query)
}

// EntryNeighbours returns the entries adjacent to this one in the query's order.
func (a *uiStore) EntryNeighbours(userID string, query model.EntryQuery, entry *model.Entry) (*model.Entry, *model.Entry, error) {
	return a.store.EntryNeighbours(userID, query, entry)
}

// CountEntries returns how many rows the query selects.
func (a *uiStore) CountEntries(userID string, query model.EntryQuery) (int, error) {
	return a.store.CountEntries(userID, query)
}

// EntryByID returns one of a reader's entries.
func (a *uiStore) EntryByID(userID, entryID string) (*model.Entry, error) {
	return a.store.EntryByID(userID, entryID)
}

// SetEntriesStatus marks entries read or unread.
func (a *uiStore) SetEntriesStatus(userID string, entryIDs []string, status string) (int, error) {
	return a.store.SetEntriesStatus(userID, entryIDs, status)
}

// ToggleStarred flips one entry's bookmark.
func (a *uiStore) ToggleStarred(userID, entryID string) error {
	return a.store.ToggleStarred(userID, entryID)
}

// FlushHistory deletes a reader's read entries.
func (a *uiStore) FlushHistory(userID string) error {
	return a.store.FlushHistory(userID)
}

// Categories returns a reader's categories.
func (a *uiStore) Categories(userID string) (model.Categories, error) {
	return a.store.Categories(userID)
}

// Feeds returns a reader's feeds.
func (a *uiStore) Feeds(userID string) (model.Feeds, error) {
	return a.store.Feeds(userID)
}

// FeedByID returns one of a reader's feeds.
func (a *uiStore) FeedByID(userID, feedID string) (*model.Feed, error) {
	return a.store.FeedByID(userID, feedID)
}

// FeedCounters returns the per-feed tally.
func (a *uiStore) FeedCounters(userID string) (*model.FeedCounters, error) {
	return a.store.FeedCounters(userID)
}

// MarkFeedAsRead marks a feed's unread entries read.
func (a *uiStore) MarkFeedAsRead(userID, feedID string, beforeTime time.Time) error {
	return a.store.MarkFeedAsRead(userID, feedID, beforeTime)
}

// MarkCategoryAsRead marks a category's unread entries read.
func (a *uiStore) MarkCategoryAsRead(userID, categoryID string, beforeTime time.Time) error {
	return a.store.MarkCategoryAsRead(userID, categoryID, beforeTime)
}

// MarkAllAsRead marks every unread entry read.
func (a *uiStore) MarkAllAsRead(userID string) error {
	return a.store.MarkAllAsRead(userID)
}

// EntryShareCode returns an entry's share code.
func (a *uiStore) EntryShareCode(userID, entryID string) (string, bool, error) {
	return a.store.EntryShareCode(userID, entryID)
}

// UnshareEntry clears an entry's share code.
func (a *uiStore) UnshareEntry(userID, entryID string) error {
	return a.store.UnshareEntry(userID, entryID)
}

// CreateFeed inserts an imported feed.
func (a *uiStore) CreateFeed(feed *model.Feed) error {
	return a.store.CreateFeed(feed)
}

// FeedURLExists reports whether the reader already subscribes to this URL.
//
// A read failure answers false, which lets an import proceed: the unique index on
// (user, feed_url) is the real guarantee if it was in fact a duplicate, and
// refusing every feed because the lookup failed would be a worse outcome than a
// duplicate that the index then catches.
func (a *uiStore) FeedURLExists(userID, feedURL string) bool {
	exists, err := a.store.FeedURLExists(userID, feedURL)
	if err != nil {
		return false
	}
	return exists
}

// FirstCategory returns a reader's first category.
func (a *uiStore) FirstCategory(userID string) (*model.Category, error) {
	return a.store.FirstCategory(userID)
}

// CategoryByTitle returns a reader's category by title.
func (a *uiStore) CategoryByTitle(userID, title string) (*model.Category, error) {
	return a.store.CategoryByTitle(userID, title)
}

// CreateCategory inserts a category.
func (a *uiStore) CreateCategory(category *model.Category) error {
	return a.store.CreateCategory(category)
}

// Category returns one of a reader's categories.
func (a *uiStore) Category(userID, categoryID string) (*model.Category, error) {
	return a.store.Category(userID, categoryID)
}

// UpdateCategory renames a category.
func (a *uiStore) UpdateCategory(category *model.Category) error {
	return a.store.UpdateCategory(category)
}

// RemoveCategory deletes a category and its feeds.
func (a *uiStore) RemoveCategory(userID, categoryID string) error {
	return a.store.RemoveCategory(userID, categoryID)
}

// AnotherCategoryExists reports whether the title is taken by a DIFFERENT row.
func (a *uiStore) AnotherCategoryExists(userID, categoryID, title string) (bool, error) {
	return a.store.AnotherCategoryExists(userID, categoryID, title)
}

// UpdateFeed saves a feed's changed settings.
func (a *uiStore) UpdateFeed(feed *model.Feed) error {
	return a.store.UpdateFeed(feed)
}

// RemoveFeed deletes a feed and its entries.
func (a *uiStore) RemoveFeed(userID, feedID string) error {
	return a.store.RemoveFeed(userID, feedID)
}

// IconByID returns a stored icon's bytes, for the /feed-icon route.
func (a *uiStore) IconByID(iconID string) (*model.Icon, error) {
	return a.store.IconByID(iconID)
}

// UpdateEntryContent saves an edited body — a scrape, or a playback position.
func (a *uiStore) UpdateEntryContent(entry *model.Entry) error {
	return a.store.UpdateEntryContent(entry)
}

// EntryByShareCode returns the entry a share code names, for the public page.
func (a *uiStore) EntryByShareCode(code string) (*model.Entry, error) {
	return a.store.EntryByShareCode(code)
}
