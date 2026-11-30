package flarum

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/domain"
)

// The COMPOSER's poll — upstream's `addComposerItems` and
// `SavePollsToDatabase`.
//
// The poll rides on the post create request as `attributes.poll`, and the
// server stores it INSIDE the post's transaction. These tests drive the two
// composers' endpoints (a new discussion and a reply), the rollback when the
// payload cannot be honoured, and the two flags the control branches on — so a
// control that is offered is a control the save accepts.

// composerPoll is the document the composer's `data()` adds.
//
// It is upstream's shape: the options are `[{answer}]` objects, because that
// is what its `CreatePollHandler` reads.
const composerPoll = `"poll":{"question":"Which one?",` +
	`"options":[{"answer":"First"},{"answer":"Second"}],` +
	`"allowMultipleVotes":false,"maxVotes":0,"publicPoll":false,"hideVotes":false}`

// TestPolls_TheComposerCreatesADiscussionWithAPoll pins the new-discussion
// path: one request carries the discussion, its first post and the poll — and
// the poll hangs off the FIRST POST, which is what the discussion page renders.
func TestPolls_TheComposerCreatesADiscussionWithAPoll(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "composer_discussion")

	body := `{"data":{"type":"discussions","attributes":{"title":"Composed","content":"The body",` + composerPoll + `}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/discussions", body, cookies)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].(map[string]any)
	require.True(t, ok, "the answer must carry the discussion: %s", recorder.Body.String())

	discussionID, ok := data["id"].(string)
	require.True(t, ok, "the discussion must carry an id: %v", data)
	require.NotEmpty(t, discussionID)

	postID := postIDOf(t, app, discussionID)
	assert.Equal(t, 1, countPollsForPost(t, app, postID), "the first post carries the poll")

	attributes := discussionAttributes(t, handler, discussionID, cookies)
	assert.Equal(t, true, attributes["hasPoll"], "the discussion reports the poll: %v", attributes)
}

// TestPolls_TheComposerCreatesAReplyWithAPoll pins the reply path.
func TestPolls_TheComposerCreatesAReplyWithAPoll(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "composer_reply")

	discussionID, _ := seedDiscussion(t, app, "Reply here", "Hello")

	body := `{"data":{"type":"posts","attributes":{"content":"A reply",` + composerPoll + `},` +
		`"relationships":{"discussion":{"data":{"type":"discussions","id":"` + discussionID + `"}}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/posts", body, cookies)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].(map[string]any)
	require.True(t, ok, "the answer must carry the post: %s", recorder.Body.String())

	postID, ok := data["id"].(string)
	require.True(t, ok, "the post must carry an id: %v", data)
	require.NotEmpty(t, postID)

	assert.Equal(t, 1, countPollsForPost(t, app, postID), "the reply carries the poll")
}

// TestPolls_AnInvalidComposerPollRollsThePostBack pins the transaction.
//
// A poll without a question is not a poll, and the answer is not "a reply
// without its poll": the whole creation is refused, so nothing is left behind.
// That is upstream's afterSave-inside-Saving behaviour, and the reason the
// contributor runs on the transaction-bound app.
func TestPolls_AnInvalidComposerPollRollsThePostBack(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "composer_invalid")

	body := `{"data":{"type":"discussions","attributes":{"title":"No question","content":"Body",` +
		`"poll":{"question":"","options":[{"answer":"One"},{"answer":"Two"}]}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/discussions", body, cookies)
	assert.Equal(t, http.StatusUnprocessableEntity, recorder.Code, recorder.Body.String())

	assert.Equal(t, 0, countDiscussionsTitled(t, app, "No question"), "the discussion must not exist")
}

// TestPolls_TheComposerControlAndTheServerAgree pins the gate.
//
// Upstream's composer reads `discussion.canStartPoll()` for a reply and
// `forum.canStartPolls` for a new discussion, and its listener asks the same
// question again on the server. Removing `polls.start` must therefore turn all
// three answers off — a control offered where the save is refused is the dead
// affordance this extension has already shipped once.
func TestPolls_TheComposerControlAndTheServerAgree(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "composer_denied")

	discussionID, _ := seedDiscussion(t, app, "Scoped", "Hello")

	// Before: the member holds the grant, so the flags say yes.
	attributes := discussionAttributes(t, handler, discussionID, cookies)
	require.Equal(t, true, attributes["canStartPoll"], "the member may start a poll: %v", attributes)
	assert.Equal(t, true, forumDocumentAttributes(t, handler, cookies)["canStartPolls"],
		"the forum document says the member may start polls")

	removeMemberPermission(t, app, domain.PermissionStartPoll)

	// After: the discussion's flag, the forum's flag and the write all agree.
	attributes = discussionAttributes(t, handler, discussionID, cookies)
	assert.Equal(t, false, attributes["canStartPoll"], "the discussion flag must follow the grant: %v", attributes)

	assert.Equal(t, false, forumDocumentAttributes(t, handler, cookies)["canStartPolls"],
		"the forum document must follow the grant")

	body := `{"data":{"type":"discussions","attributes":{"title":"Denied","content":"Body",` + composerPoll + `}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/discussions", body, cookies)
	assert.Equal(t, http.StatusUnprocessableEntity, recorder.Code, recorder.Body.String())

	assert.Equal(t, 0, countDiscussionsTitled(t, app, "Denied"), "a refused poll leaves no discussion")
}

// TestPolls_TheRouteAcceptsTheComposerOptionShape pins the shared parser.
//
// The post control and the composer send the same document (`options` as
// `[{answer}]` objects), and the create route accepts it — one parser, so the
// two surfaces cannot drift into accepting different polls.
func TestPolls_TheRouteAcceptsTheComposerOptionShape(t *testing.T) {
	app, handler := newTestForum(t)

	author, cookies := memberSession(t, app, "composer_route")
	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "Route shape", "Hello")
	postID := postIDOf(t, app, discussionID)

	body := `{"data":{"type":"polls","attributes":{"question":"Route?","options":[{"answer":"One"},{"answer":"Two"}]},` +
		`"relationships":{"post":{"data":{"type":"posts","id":"` + postID + `"}}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/polls", body, cookies)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())

	assert.Equal(t, 1, countPollsForPost(t, app, postID), "the route creates the poll from the option objects")
}

// forumDocumentAttributes fetches `GET /forum/api` and returns its attributes.
//
// The document lives at the path WITHOUT a trailing slash: `resourceAttributes`
// appends one, which the SPA's catch-all would answer.
func forumDocumentAttributes(t *testing.T, handler http.Handler, cookies []*http.Cookie) map[string]any {
	t.Helper()

	recorder := do(t, handler, http.MethodGet, "/forum/api", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].(map[string]any)
	require.True(t, ok, "the forum document must carry a data object: %s", recorder.Body.String())

	attributes, ok := data["attributes"].(map[string]any)
	require.True(t, ok, "the forum document must carry attributes: %v", data)

	return attributes
}

// countDiscussionsTitled counts the discussions with a title.
func countDiscussionsTitled(t *testing.T, app core.App, title string) int {
	t.Helper()

	records, err := app.FindRecordsByFilter(
		mustCollection(t, app, "forum_discussions"),
		"title = {:title}", "", 0, 0,
		map[string]any{"title": title},
	)
	require.NoError(t, err)

	return len(records)
}
