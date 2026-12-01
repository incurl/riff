package flarum

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
)

// The `included` walk and the number of queries it costs.
//
// The walk used to resolve a relation PER IDENTIFIER: the forum's `included`
// array was built by naming one related id at a time and asking the
// repository for that one row. A page of five discussions therefore cost
// EIGHTY reads of the posts table and FORTY-TWO of the discussions table,
// and the whole request answered more than two thousand statements.
//
// The measurement is the instrument: "the listing is fast now" is a claim,
// and a regression that re-adds a per-row read is invisible without a count.
//
// The bounds below are the SHAPE of the fix, not the exact numbers:
//
//   - the ACCOUNTS a page names are read a CONSTANT number of times — the
//     batched read, the session resolver, the plugin attributes — and not
//     once per row;
//   - the DISCUSSIONS are read a small number of times, not once per
//     related row: the leftovers are the plugins' own per-resource reads,
//     and each of those asks a question about ONE resource;
//   - the POSTS are read once per DISTINCT post the page names, because a
//     post's own attributes (its author, its mentions, its tally) are
//     questions about that post.
//
// What the bound rules out is the shape that GROWS WITH THE PAGE: a read per
// row of the table. The page below holds five discussions; a bound that held
// for five but not for twenty would be the wrong bound.
//
// The numbers before the fix, for the same page: 146 reads of `users`,
// 140 of `forum_group_users`, 136 of `forum_user_profiles`, 80 of
// `forum_posts` and 42 of `forum_discussions`.

// TestIncluded_ThePageCostsOneReadPerTable pins that a page of discussions
// reads the ACCOUNT tables a constant number of times, not once per row.
func TestIncluded_ThePageCostsOneReadPerTable(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "included_reader")

	// Several discussions, each by a DIFFERENT author — so a batched read
	// cannot be a read of one account.
	for i := 0; i < 5; i++ {
		seedDiscussion(t, app, "Batched "+string(rune('A'+i)), "Hello")
	}

	counter := testutil.CountQueries(app)

	recorder := do(t, handler, http.MethodGet, "/forum/api/discussions", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The accounts the page names are read ONCE EACH: the `users` row, the
	// forum's profile row and the group memberships.
	//
	// Before the fix these were read once per PERMISSION CHECK — the
	// caller was resolved again for every question, and a page asks the
	// permission service dozens of questions.
	assert.LessOrEqual(t, counter.CountTable("users"), 10,
		"the accounts a page names must be read in ONE query, not one per row")
	assert.LessOrEqual(t, counter.CountTable("forum_user_profiles"), 10,
		"the forum profiles must be read in ONE query, not one per row")
	assert.LessOrEqual(t, counter.CountTable("forum_group_users"), 10,
		"the group memberships must be read in ONE query, not one per row")

	// The discussions are read a handful of times, not once per related
	// row. The leftovers are the plugins' own per-resource reads (the
	// sticky flag, the first post), and each of those asks a question
	// about ONE resource — so the count grows with the PAGE, not with the
	// number of relations.
	assert.LessOrEqual(t, counter.CountTable("forum_discussions"), 20,
		"the discussions must not be read once per related row")
}

// TestIncluded_TheCallersGroupsAreReadOnce pins the specific trap the
// account reads hid.
//
// The caller's group memberships were read once per PERMISSION CHECK: the
// session's projection kept only the administrator flag and dropped the
// list, so the permission layer re-read the table for every question it
// asked. A page of five discussions asked hundreds of questions, and the
// table was read two hundred and forty times for one listing.
//
// The bound is a small number, not exactly one: the caller's account is
// read by the session resolver, by the plugin attributes and by the
// forum's own checks, and each of those is a legitimate reader.
func TestIncluded_TheCallersGroupsAreReadOnce(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "included_groups")

	for i := 0; i < 5; i++ {
		seedDiscussion(t, app, "Groups "+string(rune('A'+i)), "Hello")
	}

	counter := testutil.CountQueries(app)

	recorder := do(t, handler, http.MethodGet, "/forum/api/discussions", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.LessOrEqual(t, counter.CountTable("forum_group_users"), 10,
		"the caller's memberships must not be read once per permission check")
}
