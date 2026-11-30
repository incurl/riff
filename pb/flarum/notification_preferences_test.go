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

// The settings page's notification grid.
//
// The grid renders one row per notification KIND and one column per CHANNEL
// (the web alert and the email), and every cell is a checkbox.
//
// The cell is DISABLED unless the reader's `preferences` map NAMES the key:
//
//	disabled={!(key in preferences)}
//
// which is upstream's rule \u2014 a kind nobody declared has no preference, so
// there is nothing to toggle.
//
// The key is `notify_{kind}_{channel}`, so the two halves have to agree: the
// grid asks for the key the BACKEND publishes. When they disagree the
// checkbox is disabled and the reader cannot turn the notification on \u2014
// which is a control that changes nothing, and it looks like a broken page
// rather than a missing kind.
//
// These tests pin the agreement in both directions.

// notificationGridKeys returns the keys the settings grid asks for.
//
// The types are the ones the grid renders: the core's `discussionRenamed` row
// and the likes plugin's `postLiked` row (the plugin EXTENDS the grid's
// `notificationTypes`). The channels are the grid's columns.
func notificationGridKeys() []string {
	keys := []string{}
	for _, kind := range []string{"discussionRenamed", "postLiked", "userMentioned"} {
		for _, channel := range []string{"alert", "email"} {
			keys = append(keys, "notify_"+kind+"_"+channel)
		}
	}
	return keys
}

// TestNotificationPreferences_EveryGridKeyIsPublished pins that the backend
// publishes a preference for every key the grid asks for.
//
// A missing key is a DISABLED checkbox: the reader sees a control they
// cannot operate, and the notification behind it cannot be switched on.
func TestNotificationPreferences_EveryGridKeyIsPublished(t *testing.T) {
	_, _, module := newTestForumModule(t)

	defaults := module.notificationDefaults()

	for _, key := range notificationGridKeys() {
		assert.Contains(t, defaults, key,
			"the grid renders a checkbox for %q, so the server must publish it \u2014 a key it does not publish is a DISABLED checkbox", key)
	}
}

// TestNotificationPreferences_TheGridKeyIsInTheReadersMap pins the other
// half: the reader's own `preferences` attribute carries the key, which is
// what the grid reads to decide whether the cell is enabled.
//
// The map is the defaults MERGED UNDER the reader's own answers, so an
// account that never touched a preference still sees a grid of live
// controls.
func TestNotificationPreferences_TheGridKeyIsInTheReadersMap(t *testing.T) {
	app, handler := newTestForum(t)
	member, cookies := memberSession(t, app, "prefgrid")

	recorder := do(t, handler, http.MethodGet, "/forum/api/users/"+member.Id, "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].(map[string]any)
	require.True(t, ok, "the response must carry a data object")
	attributes, ok := data["attributes"].(map[string]any)
	require.True(t, ok, "the resource must carry attributes")

	preferences, ok := attributes["preferences"].(map[string]any)
	require.True(t, ok, "the resource must carry preferences: %v", attributes)

	for _, key := range notificationGridKeys() {
		assert.Contains(t, preferences, key,
			"the grid reads `preferences[%q]`, so the key must be in the map \u2014 a missing one is a disabled checkbox", key)
	}
}

// TestNotificationPreferences_TurningOneOffIsHonoured pins that a saved
// preference is READ BACK, and that the server honours it.
//
// The save is the grid's `user.save({preferences})` \u2014 a PATCH to the user
// resource carrying the whole map.
func TestNotificationPreferences_TurningOneOffIsHonoured(t *testing.T) {
	app, handler, module := newTestForumModule(t)
	member, cookies := memberSession(t, app, "prefsave")

	// The grid's save: the whole map, with one key turned off.
	body := `{"data":{"type":"users","id":"` + member.Id + `","attributes":{"preferences":{` +
		`"notify_postLiked_alert":false,` +
		`"notify_postLiked_email":false,` +
		`"notify_discussionRenamed_alert":false,` +
		`"notify_discussionRenamed_email":false}}}}`

	recorder := do(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id, body, cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// And the server honours it: the reader no longer wants the web alert.
	assert.False(t, module.repo.NotificationEnabled(member.Id, "postLiked"),
		"a saved preference must be honoured by the write path")
	assert.False(t, module.repo.NotificationEnabledOn(member.Id, "postLiked", "email"),
		"a saved EMAIL preference must be honoured independently of the bell")
}

// TestNotificationPreferences_ARenameNotifiesTheAuthor pins that the
// `discussionRenamed` kind is a kind the forum SENDS.
//
// The settings page's grid renders that row — upstream's core grid hardcodes
// it, because upstream's core sends the notification — and the checkbox is
// enabled only because the server publishes the preference.
//
// A published preference for a kind nobody sends is a control that toggles
// nothing: the reader switches off a notification that never arrives, and
// believes they have done something.
func TestNotificationPreferences_ARenameNotifiesTheAuthor(t *testing.T) {
	app, _, module := newTestForumModule(t)

	author := testUser(t, app, "rename_author")
	editor := testUser(t, app, "rename_editor")

	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "Before", "the original title")

	require.NoError(t, module.repo.UpdateDiscussionTitle(discussionID, "After", editor.Id),
		"the rename should succeed")

	// The author is told.
	rows := forumNotifications(t, app)
	require.Len(t, rows, 1, "the rename must notify the discussion's author: %v", rows)
	assert.Equal(t, domain.NotificationTypeDiscussionRenamed, rows[0].GetString("type"))
	assert.Equal(t, author.Id, rows[0].GetString("user"))
	assert.Equal(t, discussionID, rows[0].GetString("discussion"))
	assert.Equal(t, editor.Id, rows[0].GetString("from_user"))

	// The editor is NOT: they did the renaming.
	for _, row := range rows {
		assert.NotEqual(t, editor.Id, row.GetString("user"), "the editor must not be notified of their own rename")
	}
}

// TestNotificationPreferences_ARenameDoesNotNotifyTheEditor pins the
// self-rename case: a reader who renames their own discussion is not told
// about it.
func TestNotificationPreferences_ARenameDoesNotNotifyTheEditor(t *testing.T) {
	app, _, module := newTestForumModule(t)

	author := testUser(t, app, "selfrename_author")
	discussionID, _ := seedDiscussionWithAuthor(t, app, author.Id, "Before", "the original title")

	require.NoError(t, module.repo.UpdateDiscussionTitle(discussionID, "After", author.Id))

	assert.Empty(t, forumNotifications(t, app), "a self-rename notifies nobody")
}

// forumNotifications returns the forum's inbox rows.
func forumNotifications(t *testing.T, app core.App) []*core.Record {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("forum_notifications")
	require.NoError(t, err)

	records, err := app.FindAllRecords(collection, nil)
	require.NoError(t, err)

	return records
}
