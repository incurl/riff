package flarum

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The inbox row's relations travel with the response.
//
// The frontend resolves a relationship through the STORE — `fromUser()` is
// `store.getById('users', id)` — and the store is filled from
// `payload.included`. A relationship IDENTIFIER on its own therefore reads as
// an ABSENT relation: the row comes up BLANK while the unread badge still
// counts it, which is a badge beside an empty list.
//
// Upstream sends the related resources BY DEFAULT (`NotificationResource`
// declares `defaultInclude(['fromUser', 'subject', …])`) and its client asks
// for nothing itself (`NotificationListState` has no `requestParams`
// override), so the defaults are the whole contract. Measured before the fix:
// `included` was EMPTY and the inbox rendered `<span
// class="HeaderListItem-content"></span>` with no text at all.
func TestForum_TheInboxRowCarriesTheResourcesItNames(t *testing.T) {
	app, handler := newTestForum(t)

	author, authorCookies := memberSession(t, app, "inbox_author")
	liker, likerCookies := memberSession(t, app, "inbox_liker")

	// The liker's action notifies the AUTHOR, and the notification names the
	// LIKER as its `fromUser` — which is the relation the row draws.
	_, postID := seedDiscussionWithAuthor(t, app, author.Id, "Inbox", "A post")

	recorder := doWithHeaders(t, handler, http.MethodPost, "/forum/api/posts/"+postID+"/like", "{}",
		likerCookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	recorder = do(t, handler, http.MethodGet, "/forum/api/notifications", "", authorCookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].([]any)
	require.True(t, ok, "the response must carry a data array")
	require.NotEmpty(t, data, "the author must have the notification")

	// The row's `fromUser` names the liker.
	row, ok := data[0].(map[string]any)
	require.True(t, ok)

	relationships, ok := row["relationships"].(map[string]any)
	require.True(t, ok)

	fromUser, ok := relationships["fromUser"].(map[string]any)
	require.True(t, ok, "the row must name its fromUser")

	fromUserData, ok := fromUser["data"].(map[string]any)
	require.True(t, ok)

	fromUserID, isString := fromUserData["id"].(string)
	require.True(t, isString, "the fromUser identifier must carry an id")
	require.Equal(t, liker.Id, fromUserID)

	// AND that identifier's RESOURCE has to be in `included`, or the store
	// cannot resolve it and the row renders with no author at all.
	included, ok := document["included"].([]any)
	require.True(t, ok, "the response must carry an included array")

	includedIDs := make(map[string]bool, len(included))
	for _, entry := range included {
		resource, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := resource["id"].(string); ok {
			includedIDs[id] = true
		}
	}

	assert.True(t, includedIDs[fromUserID],
		"the fromUser resource must travel with the response, or the inbox row is blank")
}
