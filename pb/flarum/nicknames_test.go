package flarum

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The nickname is the name the forum shows.
//
// Upstream's `flarum/nicknames` extension is a DISPLAY-NAME DRIVER: the
// nickname is a column, and the driver is what makes it the name every
// reader sees. A forum that leaves the driver on "username" keeps the
// nickname as profile data nobody sees — which is why upstream's admin
// page warns when the driver is wrong.
//
// The three things pinned here are the three a reader's eye depends on:
//
//   - the nickname REPLACES the username as the display name;
//   - it falls back to the username when the account has none;
//   - the DRIVER IS THE SWITCH: with the driver off, the nickname is
//     invisible again.
func TestNicknames_TheNicknameIsTheDisplayName(t *testing.T) {
	app, handler := newTestForum(t)

	member, cookies := memberSession(t, app, "nick_member")

	// The driver ON, which is what the operator chooses on the Basics
	// page.
	setForumSetting(t, app, "display_name_driver", "nickname")

	// The member sets a nickname.
	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Ada Lovelace"}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The account's display name is the nickname.
	attributes := resourceAttributes(t, handler, "users/"+member.Id, cookies)
	assert.Equal(t, "Ada Lovelace", attributes["displayName"],
		"the nickname must be the display name when the driver is on")
}

// The driver is the switch: a nickname written while it is off is
// invisible, and it becomes visible when the operator turns it on.
//
// This is upstream's own arrangement — the driver is what makes the
// nickname the name — and it is why the write is refused while the
// driver is off: a nickname stored invisibly would appear as a display
// name the moment the driver was switched on, which is a change nobody
// asked for.
func TestNicknames_TheDriverIsTheSwitch(t *testing.T) {
	app, handler := newTestForum(t)

	member, cookies := memberSession(t, app, "nick_switch")

	// The driver is OFF (the default).
	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Hidden"}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code,
		"a nickname written while the driver is off must be refused: "+recorder.Body.String())

	// And the account still shows its username.
	attributes := resourceAttributes(t, handler, "users/"+member.Id, cookies)
	assert.Equal(t, "nick_switch", attributes["displayName"],
		"the account shows its username while the driver is off")
}

// The nickname falls back to the username.
//
// Upstream's driver is `$user->nickname ?: $user->username`, so an
// account with no nickname is shown by its username — exactly as it was
// before the driver was switched on.
func TestNicknames_TheNicknameFallsBackToTheUsername(t *testing.T) {
	app, handler := newTestForum(t)

	member, cookies := memberSession(t, app, "nick_fallback")

	setForumSetting(t, app, "display_name_driver", "nickname")

	attributes := resourceAttributes(t, handler, "users/"+member.Id, cookies)
	assert.Equal(t, "nick_fallback", attributes["displayName"],
		"an account with no nickname is shown by its username")
}

// The BOOT PAYLOAD carries the nickname.
//
// The frontend reads the signed-in account from the STORE, and the store is
// filled from the boot payload's resources (`store.getById('users',
// userId)`). The payload's caller resource is built from the SESSION
// RESOLVER's projection, which is a SEPARATE one from the repository's —
// so a driver installed only on the repository left the account shown by
// its handle on the page it signed in on, while every OTHER account was
// shown by its nickname.
//
// It is the asymmetry that makes this worth a test: the account's own
// name came from one projection and everyone else's from another.
func TestNicknames_TheBootPayloadCarriesTheNickname(t *testing.T) {
	app, handler := newTestForum(t)

	member, cookies := memberSession(t, app, "nick_payload")

	setForumSetting(t, app, "display_name_driver", "nickname")

	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Ada Lovelace"}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The payload the page boots from.
	recorder = do(t, handler, http.MethodGet, "/forum/", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.Contains(t, recorder.Body.String(), "Ada Lovelace",
		"the boot payload must carry the nickname: the frontend reads the account from the store")
}

// Switching the driver OFF takes effect WITHOUT a restart.
//
// The driver is installed once, at boot, and the operator's choice is a
// SETTING — so a save has to re-evaluate it. Otherwise an operator who
// switched the driver off would keep seeing nicknames until the process
// restarted, which reads as a switch that does not work.
func TestNicknames_SwitchingTheDriverOffTakesEffectWithoutARestart(t *testing.T) {
	app, handler := newTestForum(t)

	member, cookies := memberSession(t, app, "nick_live")

	setForumSetting(t, app, "display_name_driver", "nickname")

	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Ada Lovelace"}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	attributes := resourceAttributes(t, handler, "users/"+member.Id, cookies)
	require.Equal(t, "Ada Lovelace", attributes["displayName"])

	// The operator switches the driver off, through the API save.
	//
	// The save is what re-evaluates the driver, and `display_name_driver`
	// is among the keys it carries.
	setForumSetting(t, app, "display_name_driver", "username")

	attributes = resourceAttributes(t, handler, "users/"+member.Id, cookies)
	assert.Equal(t, "nick_live", attributes["displayName"],
		"switching the driver off must take effect without a restart")
}

// The Basics page OFFERS the driver.
//
// The admin application lists a driver for every identifier the server
// publishes (`app.data.displayNameDrivers`) and renders the select only when
// there is MORE THAN ONE. So a list that named the core's driver alone left
// the operator with no select at all: the extension was installed, its
// driver worked, and the setting could not be chosen.
func TestNicknames_TheBasicsPayloadOffersTheDriver(t *testing.T) {
	app, handler := newTestForum(t)

	admin := testSuperuser(t, app)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", sessionCookies(admin[0].Value, admin[1].Value))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	payload := bootPayloadOf(t, recorder)

	require.Contains(t, payload.DisplayNameDrivers, "username",
		"the core's own driver must still be offered")
	require.Contains(t, payload.DisplayNameDrivers, "nickname",
		"a driver a plugin registered must be offered: without it the Basics page renders no select at all")
}

// The nickname's rules are the operator's.
//
// Upstream applies them in one validator: the link-syntax characters are
// rejected, the operator's regex is applied, the length bounds are
// applied, and the nickname is unique across accounts when the operator
// asks for it.
func TestNicknames_TheNicknameObeysTheRules(t *testing.T) {
	app, handler := newTestForum(t)

	member, cookies := memberSession(t, app, "nick_rules")

	setForumSetting(t, app, "display_name_driver", "nickname")

	// The link-syntax characters: an email client may render a display
	// name as a hyperlink around them.
	recorder := doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Ada [Admin]"}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code,
		"the link-syntax characters must be refused: "+recorder.Body.String())

	// The length bound.
	setForumSetting(t, app, "flarum-nicknames.min", "20")

	recorder = doWithHeaders(t, handler, http.MethodPatch, "/forum/api/users/"+member.Id,
		`{"data":{"type":"users","id":"`+member.Id+`","attributes":{"nickname":"Short"}}}`,
		cookies, map[string]string{"X-CSRF-Token": "csrf-token"})
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code,
		"a nickname below the minimum must be refused: "+recorder.Body.String())
}
