package miniflux

import (
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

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

// sortColumn maps a caller's order name onto a real column.
//
// An unknown name falls back to `published_at` rather than reaching the
// database: the order is interpolated into SQL, so an unmapped value would be
// an injection point as well as a broken sort.
func sortColumn(order string) string {
	switch strings.ToLower(strings.TrimSpace(order)) {
	case "changed_at":
		return "changed_at"
	case "created", "created_at":
		return "created"
	case "title":
		return "title"
	default:
		return "published_at"
	}
}

// sortDirection maps a caller's direction onto SQL, defaulting to `asc`.
//
// Upstream's default is ascending because the unread page reads like a
// document: the oldest unread item is first.
func sortDirection(direction string) string {
	if strings.EqualFold(strings.TrimSpace(direction), "desc") {
		return "desc"
	}
	return "asc"
}

// Entries returns the entries a query selects, with their feeds resolved.
//
// Every row is scoped to the caller: the query can only ever narrow a user's
// OWN entries, never reach across users.
func (s *Store) Entries(userID string, query EntryQuery) (model.Entries, error) {
	conditions := []dbx.Expression{
		dbx.NewExp("user = {:user}", dbx.Params{"user": userID}),
	}

	if query.Status != "" {
		conditions = append(conditions, dbx.NewExp(
			"status = {:status}",
			dbx.Params{"status": entryStatus(query.Status)},
		))
	}

	if query.Starred != nil {
		conditions = append(conditions, dbx.NewExp(
			"starred = {:starred}",
			dbx.Params{"starred": *query.Starred},
		))
	}

	if query.FeedID != "" {
		conditions = append(conditions, dbx.NewExp(
			"feed = {:feed}",
			dbx.Params{"feed": query.FeedID},
		))
	}

	if query.CategoryID != "" {
		feedIDs, err := s.feedIDsInCategory(userID, query.CategoryID)
		if err != nil {
			return nil, err
		}
		if len(feedIDs) == 0 {
			// No feeds in the category means no entries, and an empty `IN`
			// list is a SQL syntax error rather than an empty result.
			return model.Entries{}, nil
		}
		conditions = append(conditions, dbx.In("feed", listOf(feedIDs)...))
	}

	if query.GloballyVisibleOnly {
		visibleFeedIDs, err := s.globallyVisibleFeedIDs(userID)
		if err != nil {
			return nil, err
		}
		if len(visibleFeedIDs) == 0 {
			return model.Entries{}, nil
		}
		conditions = append(conditions, dbx.In("feed", listOf(visibleFeedIDs)...))
	}

	if query.Search != "" {
		// A LIKE over the title and the content. It is a substring match, not
		// a ranked full-text search: upstream's ranking uses PostgreSQL's
		// tsvector, which SQLite has no equivalent of, and a LIKE is the
		// honest subset. The wildcards are added here so a caller cannot
		// inject a `%` and turn a prefix match into a full scan.
		pattern := "%" + escapeLike(query.Search) + "%"
		conditions = append(conditions, dbx.Or(
			dbx.NewExp("title LIKE {:pattern}", dbx.Params{"pattern": pattern}),
			dbx.NewExp("content LIKE {:pattern}", dbx.Params{"pattern": pattern}),
		))
	}

	if !query.BeforePublishedAt.IsZero() {
		conditions = append(conditions, dbx.NewExp(
			"published_at < {:before}",
			dbx.Params{"before": query.BeforePublishedAt.UTC().Format(pocketBaseDateLayout)},
		))
	}
	if !query.AfterPublishedAt.IsZero() {
		conditions = append(conditions, dbx.NewExp(
			"published_at > {:after}",
			dbx.Params{"after": query.AfterPublishedAt.UTC().Format(pocketBaseDateLayout)},
		))
	}
	if !query.BeforeChangedAt.IsZero() {
		conditions = append(conditions, dbx.NewExp(
			"changed_at < {:before}",
			dbx.Params{"before": query.BeforeChangedAt.UTC().Format(pocketBaseDateLayout)},
		))
	}
	if !query.AfterChangedAt.IsZero() {
		conditions = append(conditions, dbx.NewExp(
			"changed_at > {:after}",
			dbx.Params{"after": query.AfterChangedAt.UTC().Format(pocketBaseDateLayout)},
		))
	}
	if query.BeforeEntryID != "" {
		conditions = append(conditions, dbx.NewExp(
			"id < {:beforeID}",
			dbx.Params{"beforeID": query.BeforeEntryID},
		))
	}
	if query.AfterEntryID != "" {
		conditions = append(conditions, dbx.NewExp(
			"id > {:afterID}",
			dbx.Params{"afterID": query.AfterEntryID},
		))
	}

	limit := query.Limit
	if limit <= 0 || limit > model.MaxEntryLimit {
		limit = model.MaxEntryLimit
	}

	sqlQuery := s.app.RecordQuery(collectionEntries).
		Where(dbx.And(conditions...)).
		OrderBy(sortColumn(query.Order) + " " + sortDirection(query.Direction)).
		Offset(int64(query.Offset)).
		Limit(int64(limit))

	records := []*core.Record{}
	if err := sqlQuery.All(&records); err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the entries")
	}

	entries := make(model.Entries, 0, len(records))
	for _, record := range records {
		entry := recordToEntry(record)
		if !query.WithContent {
			// The column is dropped rather than transferred: a list page
			// renders a snippet, and the bodies are the bulk of the bytes.
			entry.Content = ""
		}
		entries = append(entries, entry)
	}

	if err := s.attachFeeds(userID, entries); err != nil {
		return nil, err
	}

	return entries, nil
}

// CountEntries returns how many rows a query selects, ignoring its paging.
//
// The API reports a total alongside a page, and the total must be the count of
// everything the query matches — not the length of the page, and not a count
// of rows the caller cannot see.
func (s *Store) CountEntries(userID string, query EntryQuery) (int, error) {
	entries, err := s.Entries(userID, EntryQuery{
		Status:              query.Status,
		Starred:             query.Starred,
		FeedID:              query.FeedID,
		CategoryID:          query.CategoryID,
		Search:              query.Search,
		GloballyVisibleOnly: query.GloballyVisibleOnly,
		BeforePublishedAt:   query.BeforePublishedAt,
		AfterPublishedAt:    query.AfterPublishedAt,
		BeforeChangedAt:     query.BeforeChangedAt,
		AfterChangedAt:      query.AfterChangedAt,
		BeforeEntryID:       query.BeforeEntryID,
		AfterEntryID:        query.AfterEntryID,
		Limit:               model.MaxEntryLimit,
	})
	if err != nil {
		return 0, err
	}
	return len(entries), nil
}

// globallyVisibleFeedIDs returns the feeds of the categories a reader has NOT
// hidden.
//
// This is upstream's `HideHiddenTagsFromAllDiscussionsPage` rule in the feed
// reader: a category marked hidden disappears from the unfiltered listings but
// keeps its own page, which is why the filter is only applied when the reader
// asked for no specific scope.
func (s *Store) globallyVisibleFeedIDs(userID string) ([]string, error) {
	categories, err := s.Categories(userID)
	if err != nil {
		return nil, err
	}

	hidden := map[string]struct{}{}
	for _, category := range categories {
		if category.HideGlobally {
			hidden[category.ID] = struct{}{}
		}
	}

	records, err := s.app.FindRecordsByFilter(
		collectionFeeds,
		"user = {:user}",
		"",
		0,
		0,
		map[string]any{"user": userID},
	)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not read the visible feeds")
	}

	ids := make([]string, 0, len(records))
	for _, record := range records {
		if _, isHidden := hidden[record.GetString("category")]; isHidden {
			continue
		}
		ids = append(ids, record.Id)
	}
	return ids, nil
}

// escapeLike neutralises the wildcards in a caller's search text.
//
// Without it a search for `100%` becomes a prefix match on a literal percent
// sign, and a search for `_` matches every row with at least one character.
func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

// tombstone records that a reader deleted a (feed, hash) pair, so the next
// refresh does not recreate the entry.
func (s *Store) tombstone(userID, feedID, hash string) error {
	if hash == "" {
		return nil
	}

	// Already tombstoned: nothing to write.
	existing, err := s.entryTombstoned(feedID, hash)
	if err != nil {
		return err
	}
	if existing {
		return nil
	}

	collection, err := s.app.FindCachedCollectionByNameOrId(collectionTombstones)
	if err != nil {
		return errors.Wrap(err, "miniflux: the tombstones collection is missing")
	}

	record := core.NewRecord(collection)
	record.Set("user", userID)
	record.Set("feed", feedID)
	record.Set("hash", hash)
	if err := s.app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not record the tombstone")
	}
	return nil
}

// DeleteEntry removes one entry and tombstones it, so a later refresh does not
// bring it back.
//
// The tombstone is the whole point: a deletion that the next poll undoes is
// not a deletion, and a reader would report it as a bug rather than as a
// scheduling detail.
func (s *Store) DeleteEntry(userID, entryID string) error {
	record, err := s.findScoped(collectionEntries, entryID, userID)
	if err != nil {
		return err
	}

	feedID := record.GetString("feed")
	hash := record.GetString("hash")

	if err := s.app.Delete(record); err != nil {
		return errors.Wrap(err, "miniflux: could not delete the entry")
	}

	return s.tombstone(userID, feedID, hash)
}
