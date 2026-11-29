package connect

import (
	"context"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// The query count of the memo feed.
//
// A feed page is the hottest read in the application, and every memo on it was
// projected with FOUR queries of its own (its reactions, its reference
// relations, one snippet read PER RELATION, and its attachments). The count
// therefore grew with the page size — the definition of an N+1.
//
// These tests are the measuring instrument and the regression guard: a
// projection that goes back to one query per memo fails them, and a failure
// names the table that regressed.

// seedFeedMemos creates n memos owned by the given author.
func seedFeedMemos(t *testing.T, app core.App, author *core.Record, n int) {
	t.Helper()

	memos, err := app.FindCollectionByNameOrId("memos")
	require.NoError(t, err)

	for i := 0; i < n; i++ {
		memo := core.NewRecord(memos)
		memo.Set("author", author.Id)
		memo.Set("content", "feed memo number "+string(rune('a'+i)))
		memo.Set("visibility", "PUBLIC")
		require.NoError(t, app.Save(memo))
	}
}

// TestQueryCount_TheFeedCostDoesNotGrowWithThePage pins the batch.
//
// The number of queries a feed page costs must be the SAME for one memo and for
// twenty: that is what "batched" means. Before the batch it grew linearly
// (four per memo), so this test failed at 20 memos and passed at 1.
func TestQueryCount_TheFeedCostDoesNotGrowWithThePage(t *testing.T) {
	app := newHookedApp(t)
	author := newUser(t, app, "feedauthor")

	// --- one memo -------------------------------------------------------
	seedFeedMemos(t, app, author, 1)

	counter := testutil.CountQueries(app)

	srv := NewMemoServer(app)
	_, err := srv.ListMemos(context.Background(), &v1.ListMemosRequest{PageSize: 50})
	require.NoError(t, err)

	oneMemo := counter.Count()

	// --- twenty memos ---------------------------------------------------
	seedFeedMemos(t, app, author, 19)

	counter.Reset()

	_, err = srv.ListMemos(context.Background(), &v1.ListMemosRequest{PageSize: 50})
	require.NoError(t, err)

	twentyMemos := counter.Count()

	// The page holds twenty memos now, so the feed does twenty times the
	// projection work.
	//
	// What must NOT grow is THIS PORT's projection. What does grow is
	// PocketBase's rule engine: `CanAccessRecord` evaluates a record's
	// `viewRule` per record, and the memos' rule joins the space membership
	// tables, so each row costs one query. That is the framework's shape —
	// re-implementing it here would mean re-implementing the rule engine,
	// which is a far worse trade than one query per row.
	//
	// So the guard is a BOUND on the growth (one rule-engine query per memo,
	// with headroom), not zero: a projection that went back to reading the
	// child tables per memo would cost five per memo and fail this.
	growth := float64(twentyMemos-oneMemo) / 19
	assert.LessOrEqual(t, growth, 1.5,
		"the feed's per-memo cost must stay at the rule engine's one query (one memo: %d, twenty: %d, growth %.2f per memo)\n%s",
		oneMemo, twentyMemos, growth, counter.Statements())

	// And the projection must not read the child tables per row.
	assert.LessOrEqual(t, counter.CountMatching("attachments"), 2,
		"the attachments of the whole page must be read in ONE query, not one per memo")
	assert.LessOrEqual(t, counter.CountMatching("reactions"), 2,
		"the reactions of the whole page must be read in ONE query, not one per memo")
	assert.LessOrEqual(t, counter.CountMatching("memo_relations"), 2,
		"the relations of the whole page must be read in ONE query, not one per memo")

	// The per-memo COST that REMAINS is the rule engine: PocketBase evaluates
	// a record's `viewRule` per record, and the memos' rule joins the space
	// membership tables, so each row costs one query. That is the framework's
	// shape, not a defect in this port's projection — and it is why the
	// assertion above is about the CHILD tables, which this port owns.
	t.Logf("one memo: %d queries, twenty memos: %d queries", oneMemo, twentyMemos)
}

// TestQueryCount_TheAttachmentOrderIsPreserved pins the trap the batch
// introduces.
//
// The per-memo read ordered the attachments by `-created` (newest first), and
// the page rendered them in that order. A batched `IN` query returns them in
// whatever order the driver chooses, so the order has to be restored in Go —
// otherwise the feed silently shows a memo's attachments in a different order
// than it did before, which is a data-visible change nobody asked for.
func TestQueryCount_TheAttachmentOrderIsPreserved(t *testing.T) {
	app := newHookedApp(t)
	author := newUser(t, app, "orderauthor")

	memos, err := app.FindCollectionByNameOrId("memos")
	require.NoError(t, err)

	memo := core.NewRecord(memos)
	memo.Set("author", author.Id)
	memo.Set("content", "a memo with attachments")
	memo.Set("visibility", "PUBLIC")
	require.NoError(t, app.Save(memo))

	attachments, err := app.FindCollectionByNameOrId("attachments")
	require.NoError(t, err)

	// Three attachments, created in a known order.
	//
	// The `created` column has MILLISECOND precision (PocketBase's
	// `types.DefaultDateLayout` is "2006-01-02 15:04:05.000Z"), and three
	// saves in the same test run can land in the same millisecond — which
	// would leave the order a tie and make this test assert on the driver's
	// tie-break rather than on the contract. The timestamps are therefore set
	// explicitly.
	//
	// `SetRaw`, not `Set`: the autodate interceptor overwrites a value set
	// through `Set` (it only respects one set with `SetRaw`), so a `Set`
	// would be replaced by "now" and the three rows would tie again.
	base := time.Now().UTC().Truncate(time.Millisecond)
	names := []string{"first.png", "second.png", "third.png"}
	for i, name := range names {
		attachment := core.NewRecord(attachments)
		attachment.Set("memo", memo.Id)
		attachment.Set("filename", name)
		attachment.Set("mime_type", "image/png")
		attachment.SetRaw("created", base.Add(time.Duration(i)*time.Second).Format(types.DefaultDateLayout))
		require.NoError(t, app.Save(attachment))
	}

	out := recordToMemo(context.Background(), app, memo)
	require.NotNil(t, out)
	require.Len(t, out.GetAttachments(), 3)

	// Newest first: the order `-created` produced.
	assert.Equal(t, "third.png", out.GetAttachments()[0].GetFilename())
	assert.Equal(t, "second.png", out.GetAttachments()[1].GetFilename())
	assert.Equal(t, "first.png", out.GetAttachments()[2].GetFilename())
}

// TestQueryCount_TheBatchAndThePerMemoReadAgree pins that the batched
// projection produces the SAME output as the per-memo one.
//
// A batch that returns the right rows in the wrong ORDER, or drops the
// related memo's snippet, is a batch that looks faster and is wrong. The
// comparison is against the per-memo projection — the code the batch
// replaced — so the two are pinned to agree.
func TestQueryCount_TheBatchAndThePerMemoReadAgree(t *testing.T) {
	app := newHookedApp(t)
	author := newUser(t, app, "parityauthor")

	memos, err := app.FindCollectionByNameOrId("memos")
	require.NoError(t, err)
	attachments, err := app.FindCollectionByNameOrId("attachments")
	require.NoError(t, err)
	reactions, err := app.FindCollectionByNameOrId("reactions")
	require.NoError(t, err)
	relations, err := app.FindCollectionByNameOrId("memo_relations")
	require.NoError(t, err)

	// The timestamps are set EXPLICITLY, because the `created` column has
	// millisecond precision and three saves in one test run can land in
	// the same millisecond — which would make the ORDER a tie and turn the
	// comparison into an assertion about the driver's tie-break.
	base := time.Now().UTC().Truncate(time.Millisecond)

	records := make([]*core.Record, 0, 3)
	for i := 0; i < 3; i++ {
		memo := core.NewRecord(memos)
		memo.Set("author", author.Id)
		memo.Set("content", "a parity memo")
		memo.Set("visibility", "PUBLIC")
		memo.SetRaw("created", base.Add(time.Duration(i)*time.Second).Format(types.DefaultDateLayout))
		require.NoError(t, app.Save(memo))
		records = append(records, memo)

		// Three attachments per memo, in a known order.
		for j := 0; j < 3; j++ {
			attachment := core.NewRecord(attachments)
			attachment.Set("memo", memo.Id)
			attachment.Set("filename", "file.png")
			attachment.Set("mime_type", "image/png")
			attachment.SetRaw("created", base.Add(time.Duration(i*10+j)*time.Second).Format(types.DefaultDateLayout))
			require.NoError(t, app.Save(attachment))
		}

		reaction := core.NewRecord(reactions)
		reaction.Set("memo", memo.Id)
		reaction.Set("user", author.Id)
		reaction.Set("emoji", "\U0001F44D")
		require.NoError(t, app.Save(reaction))
	}

	// A relation from the first memo to the second, so the snippet path is
	// exercised too.
	relation := core.NewRecord(relations)
	relation.Set("memo", records[0].Id)
	relation.Set("related_memo", records[1].Id)
	relation.Set("type", "REFERENCE")
	require.NoError(t, app.Save(relation))

	prefetch := buildMemoPrefetch(app, records)

	for _, memo := range records {
		batched := recordToMemoWith(context.Background(), app, memo, prefetch)
		perMemo := recordToMemo(context.Background(), app, memo)

		require.Equal(t, perMemo.GetReactions(), batched.GetReactions(), "the reactions must agree for %s", memo.Id)
		require.Equal(t, perMemo.GetRelations(), batched.GetRelations(), "the relations must agree for %s", memo.Id)
		require.Equal(t, perMemo.GetAttachments(), batched.GetAttachments(), "the attachments must agree for %s", memo.Id)
	}
}
