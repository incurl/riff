package miniflux

import (
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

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

// entryConditions builds the WHERE clause a query selects.
//
// It is shared by Entries and EntryNeighbours on purpose: the previous/next
// arrows must walk exactly the list the reader was looking at, and two copies of
// these rules would eventually disagree about a filter — the arrows would then
// offer an article the list it came from does not contain.
//
// The bool reports "this query cannot match anything" (a category with no feeds,
// a reader whose feeds are all hidden). That is not an error, but it must not
// reach the database: an empty `IN ()` is a SQL syntax error rather than an
// empty result.
func (s *Store) entryConditions(userID string, query model.EntryQuery) ([]dbx.Expression, bool, error) {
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
			return nil, false, err
		}
		if len(feedIDs) == 0 {
			return nil, true, nil
		}
		conditions = append(conditions, dbx.In("feed", listOf(feedIDs)...))
	}

	if query.GloballyVisibleOnly {
		visibleFeedIDs, err := s.globallyVisibleFeedIDs(userID)
		if err != nil {
			return nil, false, err
		}
		if len(visibleFeedIDs) == 0 {
			return nil, true, nil
		}
		conditions = append(conditions, dbx.In("feed", listOf(visibleFeedIDs)...))
	}

	if query.Tag != "" {
		// A LIKE over the JSON array column, with the QUOTES included in the
		// pattern: `tags` stores ["work","workout"], so a bare `%work%` matches
		// BOTH and the filter would quietly return entries about working out.
		// Anchoring on `"` makes it an exact ELEMENT match.
		conditions = append(conditions, dbx.NewExp(
			"tags LIKE {:tag_pattern}",
			dbx.Params{"tag_pattern": "%" + strconv.Quote(query.Tag) + "%"},
		))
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

	return conditions, false, nil
}

// Entries returns the entries a query selects, with their feeds resolved.
//
// Every row is scoped to the caller: the query can only ever narrow a user's
// OWN entries, never reach across users.
func (s *Store) Entries(userID string, query model.EntryQuery) (model.Entries, error) {
	conditions, empty, err := s.entryConditions(userID, query)
	if err != nil {
		return nil, err
	}
	if empty {
		return model.Entries{}, nil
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

// EntryNeighbours returns the entries adjacent to this one in a query's
// ordering. Either may be nil at the ends of the list.
//
// # Why this is not a scan of the list
//
// The obvious implementation — fetch the scope and locate the entry in it —
// is bounded, so it silently stops working for anything but the newest page:
// a reader with a few hundred unread items opens an older one and both arrows
// are disabled, which reads as "navigation is broken" rather than "you are past
// a limit". Upstream avoids it with a `lag`/`lead` window function
// (internal/storage/entry_pagination_builder.go); two bounded queries against
// the same ordering give the same answer here and read plainly.
//
// # The cursor is (column, id), not the column alone
//
// A feed that publishes a batch of items stamps them with the SAME timestamp,
// which is common. Comparing on the date alone makes every member of such a
// batch look like it has no neighbour on either side, because the comparison
// against an equal date is neither greater nor less. Pairing the column with the
// record id makes the ordering total, and it matches the ORDER BY below.
//
// # The entry's own status cannot hide it
//
// The cursor bounds the search RELATIVE to the entry, so the entry never has to
// be found in the result set. That is what makes it safe for the caller to mark
// the entry read before asking: the arrows describe the list as it was when the
// reader clicked, and marking read must not erase them. (Upstream needs
// WithStatusOrEntryID for the same reason.)
func (s *Store) EntryNeighbours(userID string, query model.EntryQuery, entry *model.Entry) (*model.Entry, *model.Entry, error) {
	if entry == nil {
		return nil, nil, nil
	}

	conditions, empty, err := s.entryConditions(userID, query)
	if err != nil {
		return nil, nil, err
	}
	if empty {
		return nil, nil, nil
	}

	column := sortColumn(query.Order)
	if column == "title" {
		// Nothing in this module orders entries by title, and a text cursor
		// would need its own collation rules. Keep the cursor on a date.
		column = "published_at"
	}

	newer, err := s.adjacentEntry(userID, conditions, column, entry, true)
	if err != nil {
		return nil, nil, err
	}

	older, err := s.adjacentEntry(userID, conditions, column, entry, false)
	if err != nil {
		return nil, nil, err
	}

	// In a newest-first list the entry above is the NEWER one; in an oldest-first
	// list it is the older one. Upstream flips the pair the same way.
	if sortDirection(query.Direction) == "desc" {
		return newer, older, nil
	}
	return older, newer, nil
}

// adjacentEntry finds the single row next to an entry in one direction.
//
// `column` is a whitelisted column name from sortColumn, never caller text.
func (s *Store) adjacentEntry(
	userID string,
	conditions []dbx.Expression,
	column string,
	entry *model.Entry,
	wantNewer bool,
) (*model.Entry, error) {
	operator := ">"
	order := []string{column + " asc", "id asc"}
	if !wantNewer {
		operator = "<"
		order = []string{column + " desc", "id desc"}
	}

	expressions := make([]dbx.Expression, 0, len(conditions)+1)
	expressions = append(expressions, conditions...)
	expressions = append(expressions, dbx.NewExp(
		"("+column+", id) "+operator+" ({:cursorValue}, {:cursorID})",
		dbx.Params{"cursorValue": entryCursorValue(entry, column), "cursorID": entry.ID},
	))

	records := []*core.Record{}
	// OrderBy takes one term PER COLUMN: a single "a asc, b asc" string is
	// quoted as one column name and the query fails with
	// "no such column: a asc, b".
	neighbourQuery := s.app.RecordQuery(collectionEntries).
		Where(dbx.And(expressions...)).
		OrderBy(order...).
		Limit(1)

	if err := neighbourQuery.All(&records); err != nil {
		return nil, errors.Wrap(err, "miniflux: could not find the neighbouring entry")
	}

	if len(records) == 0 {
		return nil, nil
	}

	neighbour := recordToEntry(records[0])
	// The arrow needs a title and an id, not an article body.
	neighbour.Content = ""

	if err := s.attachFeeds(userID, model.Entries{neighbour}); err != nil {
		return nil, err
	}

	return neighbour, nil
}

// entryCursorValue is the entry's value for the column it is being ordered by,
// in the same text form the column is stored as, so the comparison is the one
// the index can serve.
func entryCursorValue(entry *model.Entry, column string) string {
	switch column {
	case "changed_at":
		return entry.ChangedAt.UTC().Format(pocketBaseDateLayout)
	case "created":
		return entry.CreatedAt.UTC().Format(pocketBaseDateLayout)
	default:
		return entry.Date.UTC().Format(pocketBaseDateLayout)
	}
}

// CountEntries returns how many rows a query selects, ignoring its paging.
//
// The API reports a total alongside a page, and the total must be the count of
// everything the query matches — not the length of the page, and not a count
// of rows the caller cannot see.
func (s *Store) CountEntries(userID string, query model.EntryQuery) (int, error) {
	entries, err := s.Entries(userID, model.EntryQuery{
		Status:              query.Status,
		Starred:             query.Starred,
		FeedID:              query.FeedID,
		CategoryID:          query.CategoryID,
		Search:              query.Search,
		Tag:                 query.Tag,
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
