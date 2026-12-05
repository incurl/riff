package api

import (
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Store is what the API needs from the module's storage.
//
// The signatures are the ones `*miniflux.Store` already has, so the concrete
// store satisfies this interface DIRECTLY — no adapter. The UI needs an adapter
// (`pb/miniflux/ui_store.go`) because its templates want a `bool` where the
// store returns `(bool, error)`; nothing here wants that, so adding one would be
// a layer with no work to do.
//
// App is on the interface because two endpoints are about PocketBase's own
// `users` collection rather than about feeds: the admin user surface and the
// API-key surface, which mints a personal access token. Routing those through
// the store would mean a dozen one-line pass-throughs whose only purpose is to
// keep a collection name out of this package; naming it where it is used is
// clearer than naming it behind an indirection.
type Store interface {
	// App is the PocketBase application.
	App() core.App

	// --- users -------------------------------------------------------

	// UserPreferences returns a reader's stored preferences.
	UserPreferences(userID string) (*model.User, error)
	// CreateUserPreferences writes the row a brand-new account has none of.
	CreateUserPreferences(user *model.User) error
	// UpdateUserPreferences saves changed preferences.
	UpdateUserPreferences(user *model.User) error

	// --- categories ---------------------------------------------------

	Categories(userID string) (model.Categories, error)
	Category(userID, categoryID string) (*model.Category, error)
	CategoryByTitle(userID, title string) (*model.Category, error)
	FirstCategory(userID string) (*model.Category, error)
	CategoryIDExists(userID, categoryID string) (bool, error)
	AnotherCategoryExists(userID, categoryID, title string) (bool, error)
	CreateCategory(category *model.Category) error
	UpdateCategory(category *model.Category) error
	RemoveCategory(userID, categoryID string) error

	// --- feeds --------------------------------------------------------

	Feeds(userID string) (model.Feeds, error)
	FeedByID(userID, feedID string) (*model.Feed, error)
	FeedURLExists(userID, feedURL string) (bool, error)
	AnotherFeedURLExists(userID, feedID, feedURL string) (bool, error)
	CreateFeed(feed *model.Feed) error
	UpdateFeed(feed *model.Feed) error
	RemoveFeed(userID, feedID string) error
	WeeklyFeedEntryCount(userID, feedID string) (int, error)
	FeedCounters(userID string) (*model.FeedCounters, error)
	DueFeeds(now time.Time, limit, errorLimit int) (model.Feeds, error)

	// --- entries ------------------------------------------------------

	Entries(userID string, query model.EntryQuery) (model.Entries, error)
	CountEntries(userID string, query model.EntryQuery) (int, error)
	EntryByID(userID, entryID string) (*model.Entry, error)
	EntryByShareCode(code string) (*model.Entry, error)
	EntryExists(feedID, hash string) (bool, error)
	CreateEntry(entry *model.Entry) error
	DeleteEntry(userID, entryID string) error
	SetEntriesStatus(userID string, entryIDs []string, status string) (int, error)
	SetEntriesStarred(userID string, entryIDs []string, starred bool) error
	ToggleStarred(userID, entryID string) error
	UpdateEntryTitleAndContent(entry *model.Entry) error
	MarkAllAsRead(userID string) error
	MarkFeedAsRead(userID, feedID string, before time.Time) error
	MarkCategoryAsRead(userID, categoryID string, before time.Time) error
	FlushHistory(userID string) error
	EntryShareCode(userID, entryID string) (string, bool, error)
	UnshareEntry(userID, entryID string) error

	// --- icons --------------------------------------------------------

	IconByID(iconID string) (*model.Icon, error)
	StoreFeedIcon(userID, feedID string, icon *model.Icon) error
}
