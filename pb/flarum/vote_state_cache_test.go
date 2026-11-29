package flarum

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
)

// The vote and like attributes are ONE question asked several times.
//
// A post carries `votes`, `hasUpvoted` and `hasDownvoted` (the gamification
// plugin) and `likesCount` and `isLiked` (the likes plugin). Each was
// computed by its own query, and the attributes are computed for EVERY post
// on a page — so a listing of twenty posts asked the vote table sixty times
// and the like table forty times, to learn twenty tallies, forty flags and
// twenty counts.
//
// The reads are now shared per request. These tests pin that the sharing
// returns the SAME answers (a cache that drifted would be worse than no
// cache) and that it actually happens.

// TestVoteState_TheThreeAttributesShareOneRead pins that the shared read
// answers all three questions about a post's votes, and that the three
// attributes cost ONE read of the vote table.
//
// The count is the instrument: three attributes, three reads before, one now.
// The assertion is on the TABLE, not on the total, because the total carries
// every other query the request makes.
func TestVoteState_TheThreeAttributesShareOneRead(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "game_shared")
	discussionID, _ := seedDiscussion(t, app, "Shared", "Hello")
	postID := postIDOf(t, app, discussionID)

	require.Equal(t, http.StatusOK, voteAs(t, handler, postID, "up", cookies).Code)

	// The counter is installed AFTER the vote is cast, so the setup does
	// not count towards the assertion.
	counter := testutil.CountQueries(app)

	// ONE request: the cache is per request, so a second request would
	// start a second cache and the count would cover two reads instead of
	// one.
	recorder := do(t, handler, http.MethodGet, "/forum/api/posts/"+postID, "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	attributes := attributesOf(t, recorder)

	// The three attributes are all present and correct.
	require.NotNil(t, attributes["votes"], "the post must carry a score: %v", attributes)
	assert.Equal(t, float64(1), attributes["votes"], "the reader's upvote is one point")
	assert.Equal(t, true, attributes["hasUpvoted"], "the reader upvoted: %v", attributes)
	assert.Equal(t, false, attributes["hasDownvoted"], "the reader did not downvote: %v", attributes)

	// And the three attributes shared ONE read of the vote table.
	//
	// The count is on the TABLE, and it excludes the collection lookup
	// (which reads `_collections`, not the votes). Before the sharing, the
	// three attributes read the table three times EACH — the tally, the
	// upvote and the downvote were three separate queries — so a post cost
	// six queries to learn one number and two flags.
	//
	// The bound is a small number rather than exactly one, because the
	// response is not only the post: it also carries the post's AUTHOR and
	// the CALLER, and each of those is a user resource whose `votes`
	// attribute is the sum of the votes on their own posts. Those are
	// different posts, so they are different reads — one per ACCOUNT.
	//
	// What the bound rules out is the per-attribute read: the tally, the
	// upvote and the downvote were three separate queries, and the
	// discussion's three were three more. Before the sharing, this request
	// read the vote table ELEVEN times; the shape that grows with the page
	// is the one the bound forbids.
	assert.LessOrEqual(t, counter.CountTable("forum_votes"), 3,
		"the three vote attributes must share ONE read of the vote table, not one each")
}

// TestVoteState_AReaderSeesTheirOwnVote pins that the shared read did not
// make the answer reader-independent.
//
// This is the trap a shared read invites: the cache key is the post, and if
// the READER were not part of it, one reader's vote would be served to
// another — and the button would show the wrong state.
func TestVoteState_AReaderSeesTheirOwnVote(t *testing.T) {
	app, handler := newTestForum(t)

	_, voterCookies := memberSession(t, app, "game_voter")
	_, otherCookies := memberSession(t, app, "game_other")

	discussionID, _ := seedDiscussion(t, app, "Owned", "Hello")
	postID := postIDOf(t, app, discussionID)

	require.Equal(t, http.StatusOK, voteAs(t, handler, postID, "up", voterCookies).Code)

	// The voter sees their own upvote.
	voterAttributes := resourceAttributes(t, handler, "posts/"+postID, voterCookies)
	assert.Equal(t, true, voterAttributes["hasUpvoted"], "the voter upvoted: %v", voterAttributes)

	// Another reader sees no vote of their own — but the same tally.
	otherAttributes := resourceAttributes(t, handler, "posts/"+postID, otherCookies)
	assert.Equal(t, false, otherAttributes["hasUpvoted"], "the other reader did not upvote: %v", otherAttributes)
	assert.Equal(t, false, otherAttributes["hasDownvoted"], "the other reader did not downvote: %v", otherAttributes)
	assert.Equal(t, float64(1), otherAttributes["votes"], "the tally is the same for everybody: %v", otherAttributes)
}

// TestLikeState_TheTwoAttributesShareOneRead pins the same for the likes
// plugin: `likesCount` and `isLiked` are one read.
func TestLikeState_TheTwoAttributesShareOneRead(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "like_shared")
	discussionID, _ := seedDiscussion(t, app, "Liked", "Hello")
	postID := postIDOf(t, app, discussionID)

	require.Equal(t, http.StatusOK, doWithHeaders(t, handler, http.MethodPost,
		"/forum/api/posts/"+postID+"/like", "{}", cookies, nil).Code)

	counter := testutil.CountQueries(app)

	// ONE request: the cache is per request, so a second request would
	// start a second cache and the count would cover two reads instead of
	// one.
	recorder := do(t, handler, http.MethodGet, "/forum/api/posts/"+postID, "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	attributes := attributesOf(t, recorder)
	require.NotNil(t, attributes["likesCount"], "the post must carry a like count: %v", attributes)
	assert.Equal(t, float64(1), attributes["likesCount"], "one like: %v", attributes)
	assert.Equal(t, true, attributes["isLiked"], "the reader liked it: %v", attributes)

	assert.LessOrEqual(t, counter.CountTable("forum_likes"), 1,
		"the two like attributes must share ONE read of the like table, not one each")
}
