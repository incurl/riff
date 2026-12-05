package model

import "time"

// MaxEntryLimit caps a page of entries.
const MaxEntryLimit = 1000

// EntryQuery is the filter a caller builds for an entry listing.
//
// It is the port of upstream's `EntryQueryBuilder`, which upstream expresses
// as a chain of `With…` calls on a struct that accumulates SQL fragments. The
// port keeps the same SET of filters and the same semantics, but as a value
// the caller fills in — a listing is a pure function of the query and the
// caller's id, which is what makes it testable and what stops a handler from
// accidentally leaving a filter half-applied.
//
// The scopes are upstream's, one per page of the UI and one per REST endpoint:
//
//	unread      status = unread
//	history     status = read
//	starred     starred = true
//	feed        one feed's entries
//	category    one category's feeds
//	search      a full-text-ish match on the title and the content
//
// An empty Status means BOTH read and unread, which is upstream's behaviour
// for `GET /v1/entries` with no status filter.
type EntryQuery struct {
	// Status restricts to `unread` or `read`. Empty means no restriction.
	Status string
	// Starred, when non-nil, restricts to bookmarked (true) or not (false).
	Starred *bool
	// FeedID restricts to one feed.
	FeedID string
	// CategoryID restricts to one category's feeds.
	CategoryID string
	// Search matches the title or the content.
	Search string
	// Tag restricts to entries carrying one tag. Tags are a JSON array on the
	// entry, not a table, so this is a membership test on that column.
	Tag string
	// GloballyVisibleOnly drops the feeds of a category the reader hid, which
	// is what the unfiltered "all entries" pages apply.
	GloballyVisibleOnly bool

	// BeforePublishedAt and AfterPublishedAt bound the publication date.
	BeforePublishedAt time.Time
	AfterPublishedAt  time.Time
	// BeforeChangedAt and AfterChangedAt bound the last change.
	BeforeChangedAt time.Time
	AfterChangedAt  time.Time
	// BeforeEntryID and AfterEntryID bound by id, which is how upstream's
	// cursor pagination walks a list without an offset.
	BeforeEntryID string
	AfterEntryID  string

	// Order is the sort column: `published_at` (the default), `changed_at` or
	// `created`. Direction is `asc` or `desc`.
	Order     string
	Direction string

	// Offset and Limit page the result. Limit is capped at model.MaxEntryLimit.
	Offset int
	Limit  int

	// WithContent loads the entry bodies. A LIST page does not need them and
	// they are by far the largest column, so a listing that omits them saves
	// most of the transfer.
	WithContent bool
}
