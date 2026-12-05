package ui

import (
	"time"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Store is the slice of the data layer the pages need.
//
// It is an interface declared HERE rather than the store's concrete type, so the
// UI package stays below pb/miniflux (which imports it) — and so a page's data
// needs are visible in one place instead of being whatever the store happens to
// expose.
//
// Only the READING surface is here. The administrative screens upstream has
// (users, API keys, sessions, WebAuthn) are not ported, so their methods are not
// part of this contract.
type Store interface {
	// UserByID returns a reader's preferences.
	UserByID(userID string) (*model.User, error)
	// UpdateUserPreferences saves a reader's changed preferences.
	UpdateUserPreferences(user *model.User) error

	// Entries returns the entries a query selects, with their feeds resolved.
	Entries(userID string, query model.EntryQuery) (model.Entries, error)
	// EntryNeighbours returns the entries adjacent to this one in the query's
	// ordering, for the page's previous/next arrows.
	//
	// It is a store call rather than two list fetches because the neighbours are
	// found RELATIVE to the entry: a scan of the list would be bounded, and the
	// arrows would go dead for any article past that bound.
	EntryNeighbours(userID string, query model.EntryQuery, entry *model.Entry) (*model.Entry, *model.Entry, error)
	// CountEntries returns how many rows the query selects, ignoring its paging.
	CountEntries(userID string, query model.EntryQuery) (int, error)
	// EntryByID returns one of a user's entries.
	EntryByID(userID, entryID string) (*model.Entry, error)

	// SetEntriesStatus marks entries read or unread, returning how many changed.
	SetEntriesStatus(userID string, entryIDs []string, status string) (int, error)
	// ToggleStarred flips one entry's bookmark.
	ToggleStarred(userID, entryID string) error
	// FlushHistory deletes a reader's READ entries.
	FlushHistory(userID string) error

	// Categories returns a reader's categories.
	Categories(userID string) (model.Categories, error)
	// Feeds returns a reader's feeds with their categories and counters.
	Feeds(userID string) (model.Feeds, error)
	// FeedByID returns one of a reader's feeds.
	FeedByID(userID, feedID string) (*model.Feed, error)
	// FeedCounters returns the per-feed read/unread tally the sidebar renders.
	FeedCounters(userID string) (*model.FeedCounters, error)

	// MarkFeedAsRead marks a feed's unread entries read.
	MarkFeedAsRead(userID, feedID string, beforeTime time.Time) error
	// MarkCategoryAsRead marks a category's unread entries read.
	MarkCategoryAsRead(userID, categoryID string, beforeTime time.Time) error
	// MarkAllAsRead marks every unread entry of a reader read.
	MarkAllAsRead(userID string) error

	// EntryShareCode returns an entry's share code, minting one on first use.
	EntryShareCode(userID, entryID string) (string, bool, error)
	// UnshareEntry clears an entry's share code.
	UnshareEntry(userID, entryID string) error

	// The OPML tool's methods (requirement 10). They are here rather than in a
	// second interface because the import/export pages are part of this UI, and a
	// reader exporting their subscriptions is reading their own feed list.
	//
	// CreateFeed inserts an imported feed.
	CreateFeed(feed *model.Feed) error
	// FeedURLExists reports whether the reader already subscribes to this URL,
	// so an import skips it rather than failing the whole document.
	FeedURLExists(userID, feedURL string) bool
	// FirstCategory returns a reader's first category, where an import puts a
	// feed whose outline names none.
	FirstCategory(userID string) (*model.Category, error)
	// CategoryByTitle returns a reader's category by title.
	CategoryByTitle(userID, title string) (*model.Category, error)
	// CreateCategory inserts a category an import needed.
	CreateCategory(category *model.Category) error

	// The category-management methods the category pages need.
	//
	// They are declared here rather than reached for through `CategoryByTitle`
	// because the pages operate on an id: a reader who renames a category must
	// not be found by a title that is about to change.

	// Category returns one of a reader's categories.
	Category(userID, categoryID string) (*model.Category, error)
	// UpdateCategory saves a renamed category.
	UpdateCategory(category *model.Category) error
	// RemoveCategory deletes a category and its feeds.
	RemoveCategory(userID, categoryID string) error
	// AnotherCategoryExists reports whether a title is taken by a DIFFERENT row,
	// so a rename to the row's own current title is allowed.
	AnotherCategoryExists(userID, categoryID, title string) (bool, error)

	// UpdateFeed saves a feed's changed settings.
	UpdateFeed(feed *model.Feed) error
	// RemoveFeed deletes a feed and its entries.
	RemoveFeed(userID, feedID string) error
	// IconByID returns a stored icon, for the /feed-icon route.
	IconByID(iconID string) (*model.Icon, error)
	// UpdateEntryContent saves an edited body (a scrape, or a playback position).
	UpdateEntryContent(entry *model.Entry) error
	// EntryByShareCode returns the entry a share code names. The code IS the
	// credential: the public share page has no account to check.
	EntryByShareCode(code string) (*model.Entry, error)
}
