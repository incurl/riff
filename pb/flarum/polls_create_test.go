package flarum

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Creating a poll — upstream's `CreatePollController` and the `polls.start`
// power behind it.
//
// The create control is gated on `post.canStartPoll`, which is upstream's
// `PostPolicy::startPoll`: `polls.start` scoped to the discussion, AND the
// right to edit the post. The flag and the route ask the same question, so a
// control that is offered is a control that works.

// TestPolls_TheAuthorMayStartAPollOnTheirOwnPost pins the happy path.
func TestPolls_TheAuthorMayStartAPollOnTheirOwnPost(t *testing.T) {
	app, handler := newTestForum(t)

	author, cookies := memberSession(t, app, "poll_creator")
	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "Poll me", "Hello")
	postID := postIDOf(t, app, discussionID)

	body := `{"data":{"type":"polls","attributes":{` +
		`"question":"Which one?",` +
		`"answers":["First","Second","Third"]` +
		`},"relationships":{"post":{"data":{"type":"posts","id":"` + postID + `"}}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/polls", body, cookies)
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())

	// The answer is the poll RESOURCE with its options, so the frontend can
	// push it into the store and render it without a refetch.
	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].(map[string]any)
	require.True(t, ok, "the answer must carry the poll resource: %s", recorder.Body.String())
	assert.Equal(t, "polls", data["type"])

	attributes, ok := data["attributes"].(map[string]any)
	require.True(t, ok, "the poll must carry attributes: %v", data)
	assert.Equal(t, "Which one?", attributes["question"])

	included, ok := document["included"].([]any)
	require.True(t, ok, "the answer must carry the options: %s", recorder.Body.String())
	assert.Len(t, included, 3, "the three options must be included")

	// And the poll really exists against the post.
	assert.Equal(t, 1, countPollsForPost(t, app, postID), "exactly one poll row")
}

// TestPolls_TheFlagAndTheRouteAgree pins that `canStartPoll` answers the same
// question the create route enforces.
func TestPolls_TheFlagAndTheRouteAgree(t *testing.T) {
	app, handler := newTestForum(t)

	author, cookies := memberSession(t, app, "poll_flag")
	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "Flagged", "Hello")
	postID := postIDOf(t, app, discussionID)

	// The flag says yes for the author's own post.
	attributes := resourceAttributes(t, handler, "posts/"+postID, cookies)
	require.Equal(t, true, attributes["canStartPoll"],
		"the author may add a poll to their own post: %v", attributes)

	// And another member's flag says no — while the route refuses them too.
	_, otherCookies := memberSession(t, app, "poll_other")
	otherAttributes := resourceAttributes(t, handler, "posts/"+postID, otherCookies)
	assert.Equal(t, false, otherAttributes["canStartPoll"],
		"another member may not add a poll to somebody else's post: %v", otherAttributes)

	body := `{"data":{"type":"polls","attributes":{"question":"Sneaky?","answers":["A","B"]},` +
		`"relationships":{"post":{"data":{"type":"posts","id":"` + postID + `"}}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/polls", body, otherCookies)
	assert.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
}

// TestPolls_AGuestMayNotStartAPoll pins the auth gate.
func TestPolls_AGuestMayNotStartAPoll(t *testing.T) {
	app, handler := newTestForum(t)

	discussionID, _ := seedDiscussion(t, app, "No guests", "Hello")
	postID := postIDOf(t, app, discussionID)

	body := `{"data":{"type":"polls","attributes":{"question":"Anon?","answers":["A","B"]},` +
		`"relationships":{"post":{"data":{"type":"posts","id":"` + postID + `"}}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/polls", body, nil)
	assert.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
}

// TestPolls_APollNeedsTwoOptions pins the validation.
//
// A poll with one option is a poll with no question: nothing to choose
// between. A partial write would leave the question on screen with nothing
// to pick.
func TestPolls_APollNeedsTwoOptions(t *testing.T) {
	app, handler := newTestForum(t)

	author, cookies := memberSession(t, app, "poll_one_option")
	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "One option", "Hello")
	postID := postIDOf(t, app, discussionID)

	body := `{"data":{"type":"polls","attributes":{"question":"Only one?","answers":["Solo"]},` +
		`"relationships":{"post":{"data":{"type":"posts","id":"` + postID + `"}}}}}`

	recorder := do(t, handler, http.MethodPost, "/forum/api/polls", body, cookies)
	assert.Equal(t, http.StatusUnprocessableEntity, recorder.Code, recorder.Body.String())

	assert.Equal(t, 0, countPollsForPost(t, app, postID), "a refused poll leaves no rows")
}

// TestPolls_TheDiscussionCarriesItsPollBadge pins `hasPoll`, which the index
// page's badge reads.
func TestPolls_TheDiscussionCarriesItsPollBadge(t *testing.T) {
	app, handler := newTestForum(t)

	discussionID, postID := seedDiscussion(t, app, "Badge me", "Hello")

	before := discussionAttributes(t, handler, discussionID, nil)
	assert.Equal(t, false, before["hasPoll"], "a discussion with no poll has no badge: %v", before)

	seedPoll(t, app, postID, "First", "Second")

	after := discussionAttributes(t, handler, discussionID, nil)
	assert.Equal(t, true, after["hasPoll"], "the badge must say the discussion has a poll: %v", after)
}

// countPollsForPost counts the poll rows attached to a post.
func countPollsForPost(t *testing.T, app core.App, postID string) int {
	t.Helper()

	records, err := app.FindAllRecords(mustCollection(t, app, "forum_polls"), nil)
	require.NoError(t, err)

	count := 0
	for _, record := range records {
		if record.GetString("post") == postID {
			count++
		}
	}
	return count
}

// TestPolls_TheCreatedPollIsOnThePost pins the second half of the create
// chain: the poll is created AND the post's own read names it.
//
// The create response carries the poll, so a client can push it into its
// store — but the poll hangs off the POST's `polls` relationship, and a store
// with the poll and a post that does not name it renders nothing: a 201, a
// closed modal, and no poll on the page.
func TestPolls_TheCreatedPollIsOnThePost(t *testing.T) {
	app, handler := newTestForum(t)

	author, cookies := memberSession(t, app, "poll_visible")
	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "Visible poll", "Hello")
	postID := postIDOf(t, app, discussionID)

	body := `{"data":{"type":"polls","attributes":{"question":"Which one?","answers":["First","Second"]},` +
		`"relationships":{"post":{"data":{"type":"posts","id":"` + postID + `"}}}}}`

	created := do(t, handler, http.MethodPost, "/forum/api/polls", body, cookies)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	var createdDocument struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &createdDocument))
	require.NotEmpty(t, createdDocument.Data.ID, "the answer must carry the poll's id: %s", created.Body.String())

	pollID := createdDocument.Data.ID

	// The post's own read carries the relationship...
	recorder := do(t, handler, http.MethodGet, "/forum/api/posts/"+postID, "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, isObject := document["data"].(map[string]any)
	require.True(t, isObject, "the answer must be a document: %s", recorder.Body.String())

	relationships, isObject := data["relationships"].(map[string]any)
	require.True(t, isObject, "the post must carry relationships: %s", recorder.Body.String())

	polls, isObject := relationships["polls"].(map[string]any)
	require.True(t, isObject, "the post must carry its polls relationship: %s", recorder.Body.String())

	identifiers, isArray := polls["data"].([]any)
	require.True(t, isArray, "the polls relationship must be a list: %s", recorder.Body.String())
	require.Len(t, identifiers, 1, "the post names the poll that was just created")

	identifier, isObject := identifiers[0].(map[string]any)
	require.True(t, isObject, "a relationship entry is an identifier")
	assert.Equal(t, pollID, identifier["id"])

	// ...and the poll RESOURCE travels in `included`, which is what fills the
	// frontend's store.
	included, isArray := document["included"].([]any)
	require.True(t, isArray, "the answer must carry its included resources: %s", recorder.Body.String())

	pollsIncluded := 0
	for _, item := range included {
		resource, isObject := item.(map[string]any)
		if isObject && resource["type"] == "polls" {
			pollsIncluded++
		}
	}

	require.Equal(t, 1, pollsIncluded, "the poll must travel as an included resource: %s", recorder.Body.String())
}
