package flarum

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/api"
)

// A profile page can EDIT the account.
//
// `UserControls` draws the pencil from `user.canEdit()`, `UserPage` draws the
// avatar editor from `canEdit() || canEditAvatar()`, and the Nicknames
// extension's nickname field lives in the `EditUserModal` that pencil opens.
// The flags were hardcoded FALSE, so a profile page offered neither control —
// and a nickname could not be changed from a profile at all, which is what
// upstream's extension is for.
//
// **EVERY FLAG HERE IS ALSO AN ENDPOINT'S ANSWER**, so this test asserts the
// FLAGS and the sibling tests assert the writes they promise:
// `TestForum_AnAdministratorChangesANicknameFromTheProfile` for `canEdit` and
// `canEditNickname`, and `TestForum_AnAvatarIsUploadedFromTheProfile` for
// `canEditAvatar`.
func TestForum_TheProfileEditFlagsAreTheEndpointsAnswers(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)
	member, memberCookies := memberSession(t, app, "flagged_member")
	_, otherCookies := memberSession(t, app, "flagged_other")

	attributesFor := func(cookies []*http.Cookie) map[string]any {
		t.Helper()

		recorder := do(t, handler, http.MethodGet, "/forum/api/users/"+member.Id, "", cookies)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		return attributesOf(t, recorder)
	}

	// The account ITSELF: it may edit its profile (the update handler admits
	// it) and its avatar, but not its groups or its credentials.
	own := attributesFor(memberCookies)
	assert.Equal(t, true, own["canEdit"], "the account may edit its own profile")
	assert.Equal(t, true, own["canEditAvatar"], "the account may change its own picture")
	assert.Equal(t, false, own["canEditGroups"], "groups are an administrator's business")
	assert.Equal(t, false, own["canEditCredentials"], "the credentials belong to the host")

	// ANOTHER MEMBER: no control at all.
	other := attributesFor(otherCookies)
	assert.Equal(t, false, other["canEdit"], "a member may not edit another account")
	assert.Equal(t, false, other["canEditAvatar"])
	assert.Equal(t, false, other["canEditGroups"])
	assert.Equal(t, false, other["canEditNickname"])

	// The ADMINISTRATOR: the pencil, the groups, the avatar — and the
	// nickname field, which is a plugin attribute gated on the caller's own
	// powers (`canEditNickname`), not on the target's.
	admin := attributesFor(adminCookies)
	assert.Equal(t, true, admin["canEdit"])
	assert.Equal(t, true, admin["canEditAvatar"])
	assert.Equal(t, true, admin["canEditGroups"])
	assert.Equal(t, true, admin["canEditNickname"],
		"an administrator may rename another account, so the modal must offer the field")
}

// The forum document carries every GROUP as a resource.
//
// Upstream's forum endpoint default-includes them (`ForumResource`:
// `Endpoint\Show::make()->defaultInclude(['groups', 'actor.groups'])`), and the
// frontend reads `app.store.all('groups')` — the edit dialog's group
// checkboxes, the group search and the admin's permission grid all do. A
// relationship's IDENTIFIER puts nothing in the store, so a document carrying
// identifiers alone left the dialog listing only the groups some other payload
// happened to carry — and an administrator could not grant a group from it.
func TestForum_TheForumDocumentCarriesEveryGroup(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)

	// The API's document.
	recorder := do(t, handler, http.MethodGet, "/forum/api", "", adminCookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	groups := map[string]bool{}
	for _, resource := range decodeDocument(t, recorder).Included {
		if resource.Type == api.TypeGroup {
			groups[resource.ID] = true
		}
	}

	require.True(t, groups["forumgroupadmin"], "the administrator group must travel as a resource")
	require.True(t, groups["forumgroupmoder"], "and so must the moderator group")

	// And the BOOT payload, which is where the SPA's store is filled: the
	// shell embeds the resources, and `app.store.pushPayload({data: …})`
	// consumes them before any page loads.
	shell := do(t, handler, http.MethodGet, "/forum/", "", adminCookies)
	require.Equal(t, http.StatusOK, shell.Code)

	payload := bootPayloadOf(t, shell)

	bootGroups := map[string]bool{}
	for _, resource := range payload.Resources {
		encoded, err := json.Marshal(resource)
		require.NoError(t, err)

		var decoded struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(encoded, &decoded))

		if decoded.Type == api.TypeGroup {
			bootGroups[decoded.ID] = true
		}
	}

	require.True(t, bootGroups["forumgroupadmin"], "the boot payload must carry the group resources too")
	require.True(t, bootGroups["forumgroupmoder"])
}

// The nickname is changed from the PROFILE page, by the modal's own payload.
//
// The avatar editor posts a multipart body, but the nickname travels as
// `data.attributes.nickname` on the account's PATCH — the extension's
// `EditUserModal.data` adds it — so this drives the same request the modal
// sends.
func TestForum_AnAdministratorChangesANicknameFromTheProfile(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)
	member, memberCookies := memberSession(t, app, "renamed_member")
	_, otherCookies := memberSession(t, app, "renamed_other")

	// The nickname IS the display name only with the driver on, which is the
	// operator's switch on the Basics page.
	setForumSetting(t, app, "display_name_driver", "nickname")

	body := `{"data":{"type":"users","id":"` + member.Id + `","attributes":{"nickname":"Ada Lovelace"}}}`

	// An administrator may rename somebody else.
	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		body, adminCookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "Ada Lovelace", attributesOf(t, recorder)["displayName"],
		"the response is the renamed account, so the store updates")

	// The name stuck, and it is the name the forum shows.
	attributes := resourceAttributes(t, handler, "users/"+member.Id, memberCookies)
	assert.Equal(t, "Ada Lovelace", attributes["displayName"])

	// ANOTHER MEMBER may not: the modal is not offered to them
	// (`canEdit` is false), and the write is refused behind it.
	refused := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Impostor"}}}`,
		otherCookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusForbidden, refused.Code,
		"a member may not rename another account: %s", refused.Body.String())
}

// The avatar editor's two requests work.
//
// `AvatarEditor.upload` posts a multipart body to
// `{apiUrl}/users/{id}/avatar` and `remove` sends a DELETE to the same URL —
// which the frontend rewrites into a POST carrying
// `X-HTTP-Method-Override`. Both write the SHARED `users.avatar` file, so the
// picture is the same one the Memos SPA, the admin UI and the wiki show.
func TestForum_AnAvatarIsUploadedFromTheProfile(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)
	member, memberCookies := memberSession(t, app, "avatar_owner")
	_, otherCookies := memberSession(t, app, "avatar_other")

	// **ANOTHER MEMBER MAY NOT.** `canEditAvatar` is false for them, and the
	// endpoint answers the same.
	refused := uploadAvatar(t, handler, otherCookies, member.Id)
	require.Equal(t, http.StatusForbidden, refused.Code, refused.Body.String())

	// The account itself may.
	uploaded := uploadAvatar(t, handler, memberCookies, member.Id)
	require.Equal(t, http.StatusOK, uploaded.Code, uploaded.Body.String())

	attributes := attributesOf(t, uploaded)
	require.Equal(t, true, attributes["hasUploadedAvatar"])
	require.Contains(t, attributes["avatarUrl"], "/forum/avatars/"+member.Id,
		"the response carries the URL the profile renders")

	// The bytes are served from the module's own route.
	served := do(t, handler, http.MethodGet, "/forum/avatars/"+member.Id, "", nil)
	require.Equal(t, http.StatusOK, served.Code, served.Body.String())
	require.Equal(t, avatarPNG, served.Body.Bytes())

	// An administrator may change another account's picture.
	adminUpload := uploadAvatar(t, handler, adminCookies, member.Id)
	require.Equal(t, http.StatusOK, adminUpload.Code, adminUpload.Body.String())

	// The removal is the frontend's POST-with-override spelling.
	removed := doWithHeaders(t, handler, http.MethodPost, "/forum/api/users/"+member.Id+"/avatar", "",
		adminCookies, map[string]string{
			"X-HTTP-Method-Override": http.MethodDelete,
			"X-CSRF-Token":           "csrf-token",
		})
	require.Equal(t, http.StatusOK, removed.Code, removed.Body.String())
	assert.Equal(t, false, attributesOf(t, removed)["hasUploadedAvatar"])

	// And the picture is gone: the 404 is what makes the frontend draw the
	// account's initials.
	gone := do(t, handler, http.MethodGet, "/forum/avatars/"+member.Id, "", nil)
	require.Equal(t, http.StatusNotFound, gone.Code)
}

// uploadAvatar posts a PNG to the account's avatar route, as the avatar
// editor does.
func uploadAvatar(t *testing.T, handler http.Handler, cookies []*http.Cookie, userID string) *httptest.ResponseRecorder {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("avatar", "avatar.png")
	require.NoError(t, err)
	_, err = part.Write(avatarPNG)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	request := httptest.NewRequest(http.MethodPost, "/forum/api/users/"+userID+"/avatar", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	for _, cookie := range cookies {
		request.AddCookie(cookie)
		if cookie.Name == "forum_csrf" {
			request.Header.Set("X-CSRF-Token", cookie.Value)
		}
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}
