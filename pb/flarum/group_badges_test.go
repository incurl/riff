package flarum

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/migrations"
	"github.com/incurl/riff/pb/flarum/repository"
)

// The built-in groups carry what their BADGE is painted with.
//
// The frontend's `GroupBadge` renders the group's ICON over the group's
// COLOUR and puts the name in a tooltip (upstream's `Badge` does the same —
// it renders `icon ? <Icon/> : &nbsp;`). A group with neither therefore
// rendered as an EMPTY chip beside the username, with a clean console and a
// 200 on the wire: nothing in the Go suite could see it.
//
// The values are upstream's (`2018_07_21_000000_seed_default_groups.php`),
// including the two it leaves blank.
func TestForum_TheBuiltInGroupsCarryTheirBadge(t *testing.T) {
	app, handler := newTestForum(t)

	admin := testSuperuser(t, app)

	recorder := do(t, handler, http.MethodGet, "/forum/api/groups", "", sessionCookies(admin[0].Value, admin[1].Value))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	type badge struct {
		name  string
		color string
		icon  string
	}

	want := map[string]badge{
		"forumgroupadmin": {name: "Admin", color: "#B72A2A", icon: "fas fa-wrench"},
		"forumgroupmoder": {name: "Moderator", color: "#80349E", icon: "fas fa-bolt"},
		// Upstream seeds these two without a badge, so a post shows a
		// moderator's chip and never a "Member" one.
		"forumgroupguest": {name: "Guest"},
		"forumgroupmembr": {name: "Member"},
	}

	document := decodeDocument(t, recorder)
	resources, ok := document.Data.([]any)
	require.True(t, ok, "the groups endpoint serves an array")

	seen := 0
	for _, entry := range resources {
		resource, ok := entry.(map[string]any)
		require.True(t, ok)

		id, ok := resource["id"].(string)
		require.True(t, ok, "a resource carries a string id")

		expected, tracked := want[id]
		if !tracked {
			continue
		}

		attributes, ok := resource["attributes"].(map[string]any)
		require.True(t, ok)

		assert.Equal(t, expected.name, attributes["nameSingular"], "the %q group's name", id)
		assert.Equal(t, expected.color, attributes["color"],
			"the %q group's badge colour: without it the badge is invisible", id)
		assert.Equal(t, expected.icon, attributes["icon"],
			"the %q group's badge glyph: the badge renders the glyph and no text", id)

		seen++
	}

	assert.Equal(t, len(want), seen, "every built-in group should be served")
}

// The USER LIST carries its group resources.
//
// `User.badges()` is `this.groups().map(g => <GroupBadge group={g} />)`, and
// `groups()` resolves each identifier through the STORE — which is filled
// from `included`. A list response carrying only the relationship's
// identifiers therefore rendered an empty badge per group, while the
// single-user handler beside it already sent them.
func TestForum_TheUserListCarriesItsGroupResources(t *testing.T) {
	app, handler := newTestForum(t)

	admin := testSuperuser(t, app)
	cookies := sessionCookies(admin[0].Value, admin[1].Value)

	member, _ := memberSession(t, app, "badge_member")

	// Put the member in the administrator group, so the row has a badge.
	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","relationships":{"groups":{"data":[{"type":"groups","id":"forumgroupadmin"}]}}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	recorder = do(t, handler, http.MethodGet, "/forum/api/users", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	found := false
	for _, resource := range decodeDocument(t, recorder).Included {
		if resource.Type != api.TypeGroup || resource.ID != "forumgroupadmin" {
			continue
		}

		found = true
		assert.Equal(t, "Admin", resource.Attributes["nameSingular"],
			"the badge's name comes from the included GROUP resource, not the identifier")
		assert.Equal(t, "#B72A2A", resource.Attributes["color"])
	}

	assert.True(t, found, "the group resources must travel with the users")
}

// An EXISTING group row is backfilled, and an operator's choice is kept.
//
// The colour and the icon were added to the seed after instances existed, and
// the seed used to skip an existing row — so every forum installed before the
// fix would keep a permanently invisible badge.
func TestForum_AnExistingGroupIsBackfilled(t *testing.T) {
	app, handler := newTestForum(t)

	registry := repository.NewRegistry(repository.DefaultPrefix)
	collection, err := app.FindCollectionByNameOrId(registry.Physical("groups"))
	require.NoError(t, err)

	// The pre-fix state: an admin group with no badge, and a moderator
	// group whose colour the operator chose.
	adminGroup, err := app.FindFirstRecordByFilter(collection, "id = {:id}", map[string]any{"id": "forumgroupadmin"})
	require.NoError(t, err)
	adminGroup.Set("color", "")
	adminGroup.Set("icon", "")
	require.NoError(t, app.Save(adminGroup))

	modGroup, err := app.FindFirstRecordByFilter(collection, "id = {:id}", map[string]any{"id": "forumgroupmoder"})
	require.NoError(t, err)
	modGroup.Set("color", "#123456")
	modGroup.Set("icon", "")
	require.NoError(t, app.Save(modGroup))

	// The next boot re-runs the seed.
	require.NoError(t, migrations.Seed(app, registry))

	admin := testSuperuser(t, app)
	recorder := do(t, handler, http.MethodGet, "/forum/api/groups", "", sessionCookies(admin[0].Value, admin[1].Value))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	attributes := func(id string) map[string]any {
		entries, ok := decodeDocument(t, recorder).Data.([]any)
		require.True(t, ok, "the groups endpoint serves an array")

		for _, entry := range entries {
			resource, ok := entry.(map[string]any)
			require.True(t, ok, "each entry is a resource object")

			if resource["id"] == id {
				attributes, ok := resource["attributes"].(map[string]any)
				require.True(t, ok, "the resource carries attributes")

				return attributes
			}
		}

		t.Fatalf("the %q group was not served", id)
		return nil
	}

	backfilled := attributes("forumgroupadmin")
	assert.Equal(t, "#B72A2A", backfilled["color"], "a blank colour is filled in")
	assert.Equal(t, "fas fa-wrench", backfilled["icon"], "a blank icon is filled in")

	kept := attributes("forumgroupmoder")
	assert.Equal(t, "#123456", kept["color"], "an operator's own colour must not be overwritten")
	assert.Equal(t, "fas fa-bolt", kept["icon"], "the missing icon is still filled in")
}

// The discussion page's author badge has its GROUP.
//
// `PostUser` renders `postUser-badges` from `user.badges()`, and `badges()`
// resolves each group through the STORE — so the group RESOURCES have to
// travel with the page. Upstream says this in its own comment on the
// discussion index include: "Without it a user arrives with no groups, which
// means no badges — and the frontend keeps that record, so their profile
// stays badge-less until the page is reloaded."
//
// The port shipped neither chain, so the chip above the avatar rendered with
// `class="Badge text-contrast--unchanged"` and a non-breaking space inside it.
func TestForum_TheDiscussionCarriesItsAuthorsGroups(t *testing.T) {
	app, handler := newTestForum(t)

	admin := testSuperuser(t, app)
	cookies := sessionCookies(admin[0].Value, admin[1].Value)

	member, _ := memberSession(t, app, "grouped_author")

	// An administrator, so the account has a group with a badge.
	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","relationships":{"groups":{"data":[{"type":"groups","id":"forumgroupadmin"}]}}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The discussion is authored by the GROUPED account: `seedDiscussion`
	// creates a fresh author of its own, which is the wrong thing here.
	discussionID, _ := seedDiscussionWithAuthor(t, app, member.Id, "Grouped thread", "Hello")

	// The discussion page loads the discussion and its post stream.
	for _, path := range []string{
		"/forum/api/discussions/" + discussionID,
		"/forum/api/posts?filter[discussion]=" + discussionID,
	} {
		recorder := do(t, handler, http.MethodGet, path, "", cookies)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

		found := false
		for _, resource := range decodeDocument(t, recorder).Included {
			if resource.Type != api.TypeGroup || resource.ID != "forumgroupadmin" {
				continue
			}

			found = true
			assert.Equal(t, "#B72A2A", resource.Attributes["color"],
				"the badge is painted with the group's colour")
			assert.Equal(t, "fas fa-wrench", resource.Attributes["icon"],
				"and draws the group's glyph — a chip with neither is an empty box")
		}

		assert.True(t, found, "%s must carry the author's group resources", path)
	}
}
