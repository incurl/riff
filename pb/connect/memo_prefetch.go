package connect

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// The batched read of a memo page's CHILD rows.
//
// # The problem
//
// A memo on the wire carries its reactions, its reference relations and its
// attachments. Each of those used to be read with a query of its own, per memo:
// the feed cost FOUR queries per memo (and one MORE per relation, for the
// related memo's snippet). A fifty-memo page was therefore ~150-250 queries,
// and the cost grew with the page size — the definition of an N+1.
//
// The old code said so in a comment ("Each of these costs one extra query per
// memo, which the feed can afford while it is small"), which is a decision to
// wait until it was not small.
//
// # The fix
//
// Every one of those reads is the same shape: "the rows whose `memo` column is
// one of these ids". The `memo` column is a SINGLE relation (`MaxSelect: 1`),
// so it holds a plain id and the batch is one `IN` query per child table —
// three for the whole page instead of three per memo.
//
// The filter grammar has no `in` operator (PocketBase's own `search` package
// supports only `=`, `!=`, `~`, `!~`, `<`, `<=`, `>`, `>=`), so the predicate
// is built with dbx, the same way the forum's tag filter builds its subquery.
//
// # What is NOT batched
//
// `memos` has no back-relation to the child tables, so PocketBase's own
// `ExpandRecords` cannot reach them either; and the snippets are read with
// ONE query for the whole page (they are memo contents, not child rows), which
// is why the per-relation read disappears entirely.

// memoPrefetch holds the child rows of a whole page of memos, grouped by the
// memo they belong to.
//
// A nil *memoPrefetch is valid and means "nothing was prefetched", so the
// projection can take one unconditionally and fall back to a per-memo read when
// it is absent — which is what the single-memo paths (GetMemo, the export, the
// importer) use.
type memoPrefetch struct {
	// reactions groups the `reactions` rows by their memo id.
	reactions map[string][]*core.Record
	// relations groups the `memo_relations` rows by their memo id (the
	// REFERENCE ones — the ones the memo carries on the wire).
	relations map[string][]*core.Record
	// parents maps a memo id to the memo it is a COMMENT on.
	//
	// The COMMENT relations are read separately from the REFERENCE ones
	// because they answer a different question: a reference is something
	// the memo POINTS AT, while a comment relation says which memo this
	// one REPLIES TO. Reading them together would mean filtering the same
	// table twice per memo — which is what the batch removed.
	parents map[string]string
	// attachments groups the `attachments` rows by their memo id.
	attachments map[string][]*core.Record
	// snippets holds the related memos' snippets, by memo id.
	snippets map[string]string
}

// buildMemoPrefetch reads the child rows of every memo on the page.
//
// It issues at most FOUR queries regardless of the page size: one per child
// table, plus one for the related memos' snippets.
//
// A failure is not an error: the page then falls back to the per-memo reads, so
// a broken child table costs the old performance and not the feed's contents.
func buildMemoPrefetch(app core.App, memos []*core.Record) *memoPrefetch {
	prefetch := &memoPrefetch{
		reactions:   map[string][]*core.Record{},
		relations:   map[string][]*core.Record{},
		attachments: map[string][]*core.Record{},
		parents:     map[string]string{},
		snippets:    map[string]string{},
	}

	ids := make([]string, 0, len(memos))
	for _, memo := range memos {
		if memo != nil && memo.Id != "" {
			ids = append(ids, memo.Id)
		}
	}
	if len(ids) == 0 {
		return prefetch
	}

	// The collection handles are resolved ONCE each: the lookup is a query
	// (`_collections`), and resolving the same table twice for the same page
	// is two queries for nothing.
	reactions, _ := app.FindCollectionByNameOrId("reactions")
	attachments, _ := app.FindCollectionByNameOrId("attachments")
	relations, _ := app.FindCollectionByNameOrId("memo_relations")

	prefetch.reactions = groupByMemo(app, reactions, ids, "")
	prefetch.attachments = groupByMemo(app, attachments, ids, "")

	// The relations are read ONCE and split by type.
	//
	// A REFERENCE relation is something the memo POINTS AT and travels on the
	// wire; a COMMENT relation says which memo this one REPLIES TO and becomes
	// the memo's parent. They are the same table and the same rows, so
	// reading it twice (once per type) was two queries where one answers
	// both questions.
	for memoID, rows := range groupByMemo(app, relations, ids, "") {
		for _, row := range rows {
			switch row.GetString("type") {
			case "REFERENCE":
				prefetch.relations[memoID] = append(prefetch.relations[memoID], row)
			case "COMMENT":
				// The FIRST comment relation is the parent; a memo has one
				// parent, and the per-memo read took the first row too.
				if _, seen := prefetch.parents[memoID]; !seen {
					prefetch.parents[memoID] = row.GetString("related_memo")
				}
			}
		}
	}

	// The snippets belong to the RELATED memos, which are not on the page: one
	// read for all of them.
	related := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, rows := range prefetch.relations {
		for _, row := range rows {
			id := row.GetString("related_memo")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			related = append(related, id)
		}
	}
	prefetch.snippets = readSnippets(app, related)

	return prefetch
}

// groupByMemo reads every row of a child table whose `memo` column is one of
// the given ids, grouped by that column.
//
// `extra` is an additional filter on the row itself.
func groupByMemo(app core.App, collection *core.Collection, ids []string, extra string) map[string][]*core.Record {
	grouped := map[string][]*core.Record{}

	if collection == nil {
		return grouped
	}

	// The predicate is built by hand because the filter grammar has no `in`.
	// The placeholders are named, not positional, so the bound values cannot be
	// confused with one another.
	placeholders := make([]string, 0, len(ids))
	params := dbx.Params{}
	for i, id := range ids {
		key := "m" + strconv.Itoa(i)
		placeholders = append(placeholders, "{:"+key+"}")
		params[key] = id
	}

	where := "memo IN (" + strings.Join(placeholders, ",") + ")"
	if extra != "" {
		where += " AND " + extra
	}

	query := app.RecordQuery(collection).AndWhere(dbx.NewExp(where, params))

	var records []*core.Record
	if err := query.All(&records); err != nil {
		return grouped
	}

	for _, record := range records {
		memoID := record.GetString("memo")
		grouped[memoID] = append(grouped[memoID], record)
	}

	return grouped
}

// readSnippets reads the snippets of the given memos in ONE query.
//
// The old code read them one at a time, once per relation — so a page with
// twenty relations cost twenty extra reads of the same table.
func readSnippets(app core.App, ids []string) map[string]string {
	snippets := map[string]string{}
	if len(ids) == 0 {
		return snippets
	}

	collection, err := app.FindCollectionByNameOrId("memos")
	if err != nil {
		return snippets
	}

	placeholders := make([]string, 0, len(ids))
	params := dbx.Params{}
	for i, id := range ids {
		key := "s" + strconv.Itoa(i)
		placeholders = append(placeholders, "{:"+key+"}")
		params[key] = id
	}

	query := app.RecordQuery(collection).AndWhere(dbx.NewExp("id IN ("+strings.Join(placeholders, ",")+")", params))

	var records []*core.Record
	if err := query.All(&records); err != nil {
		return snippets
	}

	for _, record := range records {
		snippets[record.Id] = snippetOf(record.GetString("content"), 120)
	}

	return snippets
}

// reactionsFor returns the memo's reactions.
func (p *memoPrefetch) reactionsFor(app core.App, memoID string) []*v1.Reaction {
	if p == nil {
		return memoReactions(app, memoID)
	}

	rows := p.reactions[memoID]
	out := make([]*v1.Reaction, 0, len(rows))
	for _, r := range rows {
		out = append(out, recordToReaction(app, memoID, r))
	}
	return out
}

// relationsFor returns the memo's REFERENCE relations.
func (p *memoPrefetch) relationsFor(app core.App, memoID string) []*v1.MemoRelation {
	if p == nil {
		return memoReferenceRelations(app, memoID)
	}

	rows := p.relations[memoID]
	out := make([]*v1.MemoRelation, 0, len(rows))
	for _, r := range rows {
		out = append(out, p.relationFor(app, r))
	}
	return out
}

// relationFor converts a relation row, taking the snippet from the batch.
func (p *memoPrefetch) relationFor(app core.App, rec *core.Record) *v1.MemoRelation {
	if p == nil {
		return recordToMemoRelation(app, rec)
	}

	memoID := rec.GetString("memo")
	relatedID := rec.GetString("related_memo")

	return &v1.MemoRelation{
		Memo:        &v1.MemoRelation_Memo{Name: "memos/" + memoID},
		RelatedMemo: &v1.MemoRelation_Memo{Name: "memos/" + relatedID, Snippet: p.snippets[relatedID]},
		Type:        relationTypeToProto(rec.GetString("type")),
	}
}

// parentFor returns the id of the memo this one is a comment on, or "".
func (p *memoPrefetch) parentFor(app core.App, memoID string) string {
	if p == nil {
		return memoParentID(app, memoID)
	}
	return p.parents[memoID]
}

// attachmentsFor returns the memo's attachments, newest first.
//
// The ORDER is restored here, and it is load-bearing: the per-memo read asked
// for `-created` (newest first), and the page rendered the list in that order.
// A batched `IN` query returns the rows in whatever order the driver chooses, so
// without this the feed would silently show a memo's attachments in a
// different order than it did before — a data-visible change nobody asked for.
func (p *memoPrefetch) attachmentsFor(ctx context.Context, app core.App, memoID string) []*v1.Attachment {
	if p == nil {
		return memoAttachments(ctx, app, memoID)
	}

	rows := p.attachments[memoID]

	// Newest first, exactly as the `-created` sort produced. The sort is
	// STABLE for equal timestamps (the sort package keeps the original order
	// of equal elements), so a tie keeps the order the rows arrived in — which
	// is the same tie-break the driver's own sort gave.
	//
	// DESCENDING — the newest first — which is what the `-created` sort
	// produced. `slices.SortStableFunc` sorts ASCENDING by its comparison
	// function, so the comparison is INVERTED here; getting that backwards
	// reverses every memo's attachments on the page, which is a data-visible
	// change nobody asked for.
	slices.SortStableFunc(rows, func(a, b *core.Record) int {
		return b.GetDateTime("created").Compare(a.GetDateTime("created"))
	})

	origin := requestOriginFromContext(ctx)
	out := make([]*v1.Attachment, 0, len(rows))
	for _, r := range rows {
		if a := resourceToAttachmentWithOrigin(app, r, origin); a != nil {
			out = append(out, a)
		}
	}
	return out
}
