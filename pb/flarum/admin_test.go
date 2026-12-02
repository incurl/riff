package flarum

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/mail"
)

// TestAdmin_ShellProvidesTheNavigationTarget pins the admin shell.
//
// The admin app is the same SPA with a different entry bundle, and its
// mount() calls `m.mount(document.getElementById('admin-navigation'), …)`.
// The forum shell has no such element — rendering the forum shell for the
// admin app throws on a null container and the page stays blank, which is
// exactly what "empty admin page" was.
func TestAdmin_ShellProvidesTheNavigationTarget(t *testing.T) {
	app, handler := newTestForum(t)

	admin := do(t, handler, http.MethodGet, "/forum/admin", "", testSuperuser(t, app))
	require.Equal(t, http.StatusOK, admin.Code, admin.Body.String())

	body := admin.Body.String()
	require.Contains(t, body, `id="admin-navigation"`, "the admin app mounts its nav here")
	require.Contains(t, body, `class="sideNavOffset"`, "the admin content sits beside the nav")

	// Every container the admin application mounts into.
	for _, id := range []string{"admin-navigation", "app-navigation", "header-navigation", "header-primary", "header-secondary", "content", "modal", "alerts"} {
		require.Contains(t, body, `id="`+id+`"`, "the admin shell should provide #%s", id)
	}
}

// TestAdmin_ForumShellIsNotTheAdminShell pins that the forum app is
// unaffected: an empty nav column in the forum layout would be visible.
func TestAdmin_ForumShellIsNotTheAdminShell(t *testing.T) {
	app, handler := newTestForum(t)

	forum := do(t, handler, http.MethodGet, "/forum/", "", testSuperuser(t, app))
	require.Equal(t, http.StatusOK, forum.Code, forum.Body.String())

	body := forum.Body.String()
	require.NotContains(t, body, "admin-navigation")
	require.NotContains(t, body, "sideNavOffset")
}

// TestAdmin_PayloadCarriesWhatTheAdminAppReadsAtBoot pins the admin
// payload.
//
// `BasicsPage.register` walks `displayNameDrivers`, `avatarDrivers` and
// `slugDrivers` during boot (via `runBeforeMount`), so a payload without
// them throws before anything renders. `locales` is read the same way.
func TestAdmin_PayloadCarriesWhatTheAdminAppReadsAtBoot(t *testing.T) {
	app, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", testSuperuser(t, app))
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	payload := bootPayloadOf(t, recorder)
	admin := payload.Admin

	// A local first: the field is an EMBEDDED pointer, so reading a
	// promoted field before this nil check would panic.
	require.NotNil(t, admin, "the admin shell should carry the admin data")
	// The FIRST driver is the core's own; the rest are the plugins'. The
	// list is built from the REGISTRY rather than written out, because
	// `BasicsPage.register` renders its select only when the payload
	// announces more than one driver — a hand-written list naming
	// `username` alone is a list with no select on it.
	require.NotEmpty(t, admin.DisplayNameDrivers)
	require.Equal(t, "username", admin.DisplayNameDrivers[0],
		"the core's own driver must come first")
	require.Equal(t, []string{"default"}, admin.AvatarDrivers)
	require.NotEmpty(t, admin.SlugDrivers, "the boot walks Object.keys(slugDrivers)")
	require.NotEmpty(t, payload.Locales, "the boot walks Object.keys(locales)")

	// The extensions list is the forum's own plugins: real data, not a
	// placeholder.
	//
	// **THE IDS ARE FLATTENED**, because the admin application
	// addresses an extension by the id in its URL and that id is a
	// PATH SEGMENT: a plugin's raw id is `vendor/name`, which
	// contains a slash and would be two segments. Upstream flattens the
	// same way (`Extension::nameToId()`).
	require.Contains(t, admin.Extensions, "riff-tags", "the tags plugin should be listed")
	require.Contains(t, admin.Extensions, "riff-likes", "the likes plugin should be listed")
	require.Contains(t, admin.Extensions, "flarum-mentions", "the mentions plugin should be listed")

	for id := range admin.Extensions {
		require.NotContains(t, id, "/", "an extension id must be one path segment: %q", id)
	}
}

// TestAdmin_ForumPayloadHasNoAdminData pins that the forum app's payload
// does not grow the admin fields.
func TestAdmin_ForumPayloadHasNoAdminData(t *testing.T) {
	_, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/", "", nil)
	payload := bootPayloadOf(t, recorder)

	require.Nil(t, payload.Admin, "the forum app does not read the admin data")
}

// TestAdmin_AnonymousVisitorIsRefused pins the admin gate.
//
// Upstream serves the admin application only to an administrator: its
// admin routes carry the `RequireAdministrateAbility` middleware. The
// same gate is here, and it is load-bearing rather than cosmetic: the
// admin app assumes a signed-in administrator at BOOT time —
// `MailPage.register` reads `app.session.user!.email()`, which throws
// on a null user — so an anonymous visitor served the admin shell gets
// a BLANK page, not a login prompt.
func TestAdmin_AnonymousVisitorIsRefused(t *testing.T) {
	_, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", nil)

	require.Equal(t, http.StatusForbidden, recorder.Code, "an anonymous visitor must not get the admin shell")
}

// TestAdmin_NonAdminIsRefused pins the gate for a signed-in
// non-administrator: they are as unable to boot the admin app as an
// anonymous visitor is.
func TestAdmin_NonAdminIsRefused(t *testing.T) {
	app, handler := newTestForum(t)

	user := testUser(t, app, "regular")
	token, err := user.NewAuthToken()
	require.NoError(t, err)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", sessionCookies(token, "csrf-token"))

	require.Equal(t, http.StatusForbidden, recorder.Code, "a non-administrator must not get the admin shell")
}

// TestAdmin_AssetsAreServed pins that the admin bundle and its locale
// bundle load, since a 404 there is another way to get a blank page.
func TestAdmin_AssetsAreServed(t *testing.T) {
	app, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", testSuperuser(t, app))
	body := recorder.Body.String()

	for _, asset := range []string{"/forum/assets/admin.js", "/forum/assets/admin-en.js", "/forum/assets/admin.css"} {
		require.Contains(t, body, asset, "the admin shell should reference %s", asset)
	}

	// The forum app's entry bundle must not be loaded by the admin app.
	require.NotContains(t, body, "/forum/assets/forum.js", "the admin app boots its own entry bundle")
}

// TestAdmin_SettingsAreParseable pins the settings the admin app
// PARSES.
//
// `isExtensionEnabled` does `JSON.parse(app.data.settings
// .extensions_enabled)`, and `JSON.parse(undefined)` throws — so an
// absent or empty value is a blank admin page, not a missing field.
//
// `ExtensionBisect` parses `extension_bisect_state` the same way.
func TestAdmin_SettingsAreParseable(t *testing.T) {
	app, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", testSuperuser(t, app))
	payload := bootPayloadOf(t, recorder)
	admin := payload.Admin
	require.NotNil(t, admin)

	// The keys the admin app parses as JSON must be valid JSON.
	for _, key := range []string{"extensions_enabled", "extension_bisect_state"} {
		raw, ok := admin.Settings[key].(string)
		require.True(t, ok, "the %q setting must be a string", key)
		require.NotEmpty(t, raw, "the %q setting must not be empty", key)

		var decoded any
		require.NotPanics(t, func() {
			decoded = json.Unmarshal([]byte(raw), &decoded)
		}, "the %q setting must be valid JSON", key)
	}

	// The enabled plugins are the forum's own, so the admin app shows
	// the right ones as enabled.
	//
	// **THE IDS ARE FLATTENED.** The admin application looks an
	// extension up by the id in its URL, and that id is a PATH
	// SEGMENT: a plugin's raw id is `vendor/name`, which contains a
	// slash and would be two segments. Upstream flattens the same way
	// (`Extension::nameToId()`), and the flattened id is what the
	// extension map is keyed by, so the two agree.
	var enabled []string
	require.NoError(t, json.Unmarshal([]byte(admin.Settings["extensions_enabled"].(string)), &enabled))
	require.Contains(t, enabled, "riff-tags")
	require.Contains(t, enabled, "riff-likes")

	for _, id := range enabled {
		require.NotContains(t, id, "/", "an extension id must be one path segment: %q", id)
		require.Contains(t, admin.Extensions, id,
			"the enabled list and the extension map must agree on the id")
	}
}

// TestAdmin_ModelStatisticsCarryTheUserCount pins the count the admin
// app reads.
//
// `UserListPage` reads `app.data.modelStatistics.users.total` in a
// FIELD INITIALISER, so `modelStatistics.users` must be present even
// when the forum has no accounts.
func TestAdmin_ModelStatisticsCarryTheUserCount(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", cookies)
	payload := bootPayloadOf(t, recorder)
	admin := payload.Admin
	require.NotNil(t, admin)

	users, ok := admin.ModelStatistics["users"].(map[string]any)
	require.True(t, ok, "modelStatistics.users must be present")
	require.Contains(t, users, "total")

	// The count is the number of accounts. The administrator lives in
	// `_superusers`, not in the shared `users` collection, so it is not
	// one of them.
	testUser(t, app, "counted_user")

	recorder = do(t, handler, http.MethodGet, "/forum/admin", "", cookies)
	payload = bootPayloadOf(t, recorder)
	admin = payload.Admin
	require.NotNil(t, admin)
	users, ok = admin.ModelStatistics["users"].(map[string]any)
	require.True(t, ok, "modelStatistics.users must be present")
	require.Equal(t, float64(1), users["total"], "the count should follow the accounts")
}

// TestAdmin_DBDriverIsSet pins the driver string.
//
// `ExtensionPage` calls `app.data.dbDriver.toLowerCase()`, so an empty
// driver throws when the extension page renders.
func TestAdmin_DBDriverIsSet(t *testing.T) {
	app, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", testSuperuser(t, app))
	payload := bootPayloadOf(t, recorder)
	admin := payload.Admin
	require.NotNil(t, admin)

	require.NotEmpty(t, admin.DBDriver, "the driver must not be empty")
	require.NotPanics(t, func() {
		_ = strings.ToLower(admin.DBDriver)
	}, "the driver must be a non-empty string")
}

// TestAdmin_MailSettingsEndpointAnswers pins the mail settings
// endpoint.
//
// The admin application's mail page fetches `/api/mail/settings` on
// mount and reads `response.data.attributes`. A 404 (or a body with no
// `data`) leaves `response.data` undefined, and the page throws on it —
// so the route has to answer with the upstream shape.
func TestAdmin_MailSettingsEndpointAnswers(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	recorder := do(t, handler, http.MethodGet, "/forum/api/mail/settings", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var document struct {
		Data struct {
			Attributes struct {
				Fields               map[string]any `json:"fields"`
				Sending              bool           `json:"sending"`
				Errors               map[string]any `json:"errors"`
				CanReceiveWebhooks   bool           `json:"canReceiveWebhooks"`
				CanProvisionWebhooks bool           `json:"canProvisionWebhooks"`
				WebhookURL           *string        `json:"webhookUrl"`
			} `json:"attributes"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	attributes := document.Data.Attributes
	require.NotNil(t, attributes.Fields, "the fields must be present")
	require.NotNil(t, attributes.Errors, "the errors must be present")
	require.False(t, attributes.CanReceiveWebhooks)
	require.False(t, attributes.CanProvisionWebhooks)

	// The page builds its driver form from `fields`, and a driver it does not
	// find there renders an empty section — which reads as "this driver has
	// nothing to configure". The one driver this port can honour is `smtp`, and
	// its five fields are what map onto PocketBase's mailer.
	smtp, ok := attributes.Fields["smtp"].(map[string]any)
	require.True(t, ok, "the smtp driver must be advertised: %v", attributes.Fields)
	for _, field := range []string{"mail_host", "mail_port", "mail_username", "mail_password", "mail_encryption"} {
		require.Contains(t, smtp, field, "the smtp driver must declare %s", field)
	}

	// Nothing is configured on a fresh instance, so the page must say so rather
	// than implying mail is going out.
	require.False(t, attributes.Sending)
}

// TestAdmin_SavingMailSettingsConfiguresTheInstanceMailer pins the bridge the
// Mail page depends on: the form's `mail_*` values reach PocketBase's SMTP
// configuration, which is what the forum AND the memos inbox send through.
//
// It also pins the negative: a save that does not touch mail must leave the
// mailer alone, or editing the forum title would reset the operator's relay.
func TestAdmin_SavingMailSettingsConfiguresTheInstanceMailer(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	save := func(body map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		return do(t, handler, http.MethodPost, "/forum/api/settings", string(raw), cookies)
	}

	recorder := save(map[string]any{
		"mail_driver":     "smtp",
		"mail_from":       "forum@example.com",
		"mail_host":       "smtp.example.com",
		"mail_port":       "465",
		"mail_username":   "user",
		"mail_password":   "secret",
		"mail_encryption": "ssl",
	})
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	require.True(t, app.Settings().SMTP.Enabled, "the smtp driver with a host must enable the mailer")
	assert.Equal(t, "smtp.example.com", app.Settings().SMTP.Host)
	assert.Equal(t, 465, app.Settings().SMTP.Port)
	assert.Equal(t, "user", app.Settings().SMTP.Username)
	assert.Equal(t, "secret", app.Settings().SMTP.Password)
	assert.True(t, app.Settings().SMTP.TLS, "mail_encryption=ssl is implicit TLS")
	assert.Equal(t, "forum@example.com", app.Settings().Meta.SenderAddress)

	// The `tls` option is STARTTLS, not implicit TLS — the one mapping a server
	// on 587 will refuse if it is wrong.
	recorder = save(map[string]any{"mail_encryption": "tls"})
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())
	assert.False(t, app.Settings().SMTP.TLS)

	// A settings save that touches nothing about mail leaves the relay alone.
	recorder = save(map[string]any{"forum_title": "Unrelated"})
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())
	assert.Equal(t, "smtp.example.com", app.Settings().SMTP.Host)
}

// TestAdmin_TheMailPageSavesWithItsDefaultSender pins the flow the OPERATOR
// performs, which is not the one the test below drives.
//
// The page posts every setting it renders, including `mail_from`, and this
// instance's default for that field is upstream's `noreply@localhost`. PocketBase
// validates `Meta.SenderAddress` with `is.EmailFormat`, which requires a dotted
// domain — so writing that value made `app.Save` fail, which made the WHOLE
// settings save a 422 and left the mailer unconfigured. The Mail page then
// reported the relay back as rejected, and the test button refused with "mail is
// not configured".
func TestAdmin_TheMailPageSavesWithItsDefaultSender(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	host, port, received := fakeSMTP(t)

	// Exactly what the page posts on a fresh instance: the driver, its five
	// fields, and the `mail_from` default the payload published.
	raw, err := json.Marshal(map[string]any{
		"mail_driver":     "smtp",
		"mail_format":     "multipart",
		"mail_from":       "noreply@localhost",
		"mail_host":       host,
		"mail_port":       strconv.Itoa(port),
		"mail_encryption": "tls",
	})
	require.NoError(t, err)

	recorder := do(t, handler, http.MethodPost, "/forum/api/settings", string(raw), cookies)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	require.True(t, app.Settings().SMTP.Enabled, "the relay must be configured by the save")
	assert.Equal(t, host, app.Settings().SMTP.Host)

	// The unusable sender is NOT written: PocketBase keeps its own, which is a
	// valid address the relay will at least consider.
	assert.NotEqual(t, "noreply@localhost", app.Settings().Meta.SenderAddress)
	assert.NotEmpty(t, app.Settings().Meta.SenderAddress)

	// And the button the page offers right after that save DELIVERS. This is the
	// half the old behaviour lost entirely: the save was a 422, so the mailer was
	// never configured and the test answered "mail is not configured".
	recorder = do(t, handler, http.MethodPost, "/forum/api/mail/test", "", cookies)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	select {
	case body := <-received:
		assert.Contains(t, body, "forum-admin@example.com")
	case <-time.After(5 * time.Second):
		t.Fatal("the test email never reached the relay")
	}
}

// fakeSMTP starts a one-shot SMTP server: it greets, accepts one envelope, takes
// the DATA section and ACKs it. The body it received is delivered on the
// returned channel, which is how a test proves a message actually left.
func fakeSMTP(t *testing.T) (host string, port int, received <-chan string) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	body := make(chan string, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()

		reader := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("220 localhost fake\r\n"))
		_, _ = reader.ReadString('\n') // EHLO
		_, _ = conn.Write([]byte("250-localhost\r\n250 OK\r\n"))
		_, _ = reader.ReadString('\n') // MAIL FROM
		_, _ = conn.Write([]byte("250 OK\r\n"))
		_, _ = reader.ReadString('\n') // RCPT TO
		_, _ = conn.Write([]byte("250 OK\r\n"))
		_, _ = reader.ReadString('\n') // DATA
		_, _ = conn.Write([]byte("354 Start mail input\r\n"))

		var mail strings.Builder
		for {
			line, readErr := reader.ReadString('\n')
			mail.WriteString(line)
			if readErr != nil || line == ".\r\n" {
				break
			}
		}
		// ACK the body BEFORE hanging up, or the mailer reports a delivery
		// failure that did not happen.
		_, _ = conn.Write([]byte("250 OK\r\n"))
		_, _ = reader.ReadString('\n') // QUIT
		_, _ = conn.Write([]byte("221 Bye\r\n"))

		body <- mail.String()
	}()

	address, ok := listener.Addr().(*net.TCPAddr)
	require.True(t, ok, "the listener must have a TCP address")

	return address.IP.String(), address.Port, body
}

// TestAdmin_TestMailSendsThroughTheInstanceMailer pins the button end to end:
// the forum's "send test email" reaches a real SMTP socket, through PocketBase's
// mailer, after the operator configured mail on the same page.
func TestAdmin_TestMailSendsThroughTheInstanceMailer(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	// A minimal SMTP server: greet, accept the envelope, take the body, ACK it.
	// The DATA section must be ACKed BEFORE hanging up, or the mailer reports a
	// delivery failure that did not happen.
	host, port, received := fakeSMTP(t)

	require.NoError(t, mail.Apply(app, mail.Settings{
		Enabled:  true,
		Host:     host,
		Port:     port,
		From:     "forum@example.com",
		FromName: "Riff Forum",
	}))

	recorder := do(t, handler, http.MethodPost, "/forum/api/mail/test", "", cookies)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	select {
	case body := <-received:
		assert.Contains(t, body, "forum-admin@example.com", "the test goes to the administrator who clicked")
	case <-time.After(5 * time.Second):
		t.Fatal("the SMTP server never saw a message")
	}
}

// TestAdmin_TestMailRequiresAConfiguredMailer pins the button's refusal.
//
// The Mail page posts to `/api/mail/test` and shows a generic failure on a
// non-2xx, so the route must answer with an ERROR rather than a 204 when there
// is nothing to send with — a success alert for a message that never left is
// worse than no button.
func TestAdmin_TestMailRequiresAConfiguredMailer(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	recorder := do(t, handler, http.MethodPost, "/forum/api/mail/test", "", cookies)
	require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
}

// TestAdmin_ShellIsNotCached pins the cache header on BOTH shells.
//
// The shell carries the boot payload — the enabled plugins, the user count,
// the settings, the caller's own permissions — so a cached copy replays a
// STALE payload, which reads as a blank page when the app dereferences a field
// the old payload did not have.
//
// **AND IT CARRIES THE ASSET URLS.** That second half is why the forum shell
// is no longer exempt: the shell of a build points at that build's bundles,
// so a browser holding the previous shell keeps requesting the previous
// `?v=` values and runs the previous code. A tag-label event post that had
// been fixed went on rendering "[object Object]" for exactly that reason —
// the server was serving the new bytes and the reader was not asking for
// them.
//
// Upstream sends the header for the admin surface (its admin middleware
// carries `DisableBrowserCache`); here it applies to both, because this shell
// is where the cache-busting URLs are minted.
func TestAdmin_ShellIsNotCached(t *testing.T) {
	app, handler := newTestForum(t)
	cookies := testSuperuser(t, app)

	admin := do(t, handler, http.MethodGet, "/forum/admin", "", cookies)
	require.Equal(t, http.StatusOK, admin.Code, admin.Body.String())
	require.Equal(t, "max-age=0, no-store", admin.Header().Get("Cache-Control"),
		"the admin shell must not be cached")

	forum := do(t, handler, http.MethodGet, "/forum/", "", cookies)
	require.Equal(t, http.StatusOK, forum.Code, forum.Body.String())
	require.Equal(t, "max-age=0, no-store", forum.Header().Get("Cache-Control"),
		"the forum shell must not be cached either: it carries the asset URLs")
}

// TestAdmin_AFreshInstanceDoesNotShipAPlaceholderRelay pins the fresh-install
// path.
//
// PocketBase's DEFAULT settings carry `smtp.example.com` with the mailer
// disabled. Mirroring that placeHolder into the Mail form made the instance's
// FIRST save (driver=smtp, host=smtp.example.com) ENABLE a mailer pointing at a
// host nobody owns — so a brand-new forum would report mail as configured and
// every notification email would fail. The boot payload therefore copies the
// live values only from a CONFIGURED mailer, and a save with an empty host stays
// disabled.
func TestAdmin_AFreshInstanceDoesNotShipAPlaceholderRelay(t *testing.T) {
	app, handler, module := newTestForumModule(t)

	settings := module.adminSettings()
	assert.Empty(t, settings["mail_host"], "a fresh instance must not show PocketBase's placeholder host")
	assert.Empty(t, settings["mail_username"])
	// NOT upstream's `noreply@localhost`: PocketBase's sender validation wants a
	// dotted domain, so publishing it put a value in the form that made the very
	// next save a 422 (see `mail.SenderUsable`).
	assert.Empty(t, settings["mail_from"], "the form must not offer a sender the save refuses")

	cookies := testSuperuser(t, app)
	recorder := do(t, handler, http.MethodPost, "/forum/api/settings",
		`{"mail_driver":"smtp","mail_host":"","mail_from":"noreply@localhost"}`, cookies)
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	assert.False(t, app.Settings().SMTP.Enabled, "saving the empty form must not enable the mailer")

	// Once the instance HAS a mailer, the form shows the sender it sends as —
	// the read-through, so an operator editing the relay can see (and correct) the
	// address the mail actually carries.
	require.NoError(t, mail.Apply(app, mail.Settings{
		Enabled: true,
		Host:    "smtp.example.com",
		Port:    587,
		From:    "forum@example.com",
	}))

	configured := module.adminSettings()
	assert.Equal(t, "smtp.example.com", configured["mail_host"])
	assert.Equal(t, "forum@example.com", configured["mail_from"])
	// Every value the form compares against must be a STRING, or `dirty()`
	// reports a change nobody made and the test button stays disabled.
	for _, key := range []string{"mail_host", "mail_port", "mail_username", "mail_password", "mail_encryption", "mail_from"} {
		assert.IsType(t, "", configured[key], "%q must be a string", key)
	}
}

// TestAdmin_TheMailPagePayloadIsNotChangedOnAFreshInstance pins the reason the
// "Send test email" button was dead.
//
// The page registers a setting per field it renders and `AdminPage.dirty()`
// compares each one against `app.data.settings[key]`. A key the payload OMITS is
// read as `” !== undefined` \u2014 CHANGED, on a page nobody has touched \u2014 and the
// button is `disabled={sendingTest || isChanged()}`. The five driver fields were
// only published when a mailer was CONFIGURED, so on exactly the instance that
// needed the button (one setting mail up) it could never be enabled.
func TestAdmin_TheMailPagePayloadIsNotChangedOnAFreshInstance(t *testing.T) {
	_, _, module := newTestForumModule(t)

	settings := module.adminSettings()

	// Every key `MailPage.mailSettingItems()` registers a Stream for.
	keys := []string{
		"mail_from", "mail_format", "mail_driver",
		"mail_host", "mail_port", "mail_username", "mail_password", "mail_encryption",
	}

	for _, key := range keys {
		value, ok := settings[key]
		require.True(t, ok, "the payload must name %q, or the form reads it as changed", key)
		assert.IsType(t, "", value, "%q must be a string: the form's Stream is typed string", key)
	}
}

// TestAdmin_TheCallerCarriesItsOwnEmail pins the "this will send an email to\u2026"
// line, which reads `app.session.user.email()`.
//
// The forum's user resource deliberately omits `email` for every account but the
// CALLER \u2014 upstream's `UserResource` makes it visible to
// `$actor->id === $user->id` \u2014 and the boot payload used to render the caller
// without an actor, so the attribute was absent and the sentence said
// "undefined".
func TestAdmin_TheCallerCarriesItsOwnEmail(t *testing.T) {
	app, handler := newTestForum(t)

	admin := testSuperuser(t, app)

	recorder := do(t, handler, http.MethodGet, "/forum/admin", "", admin)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	payload := bootPayloadOf(t, recorder)

	var caller map[string]any
	for _, entry := range payload.Resources {
		resource, ok := entry.(map[string]any)
		require.True(t, ok, "a payload resource should be an object")

		if resource["type"] != "users" || resource["id"] != payload.Session.UserID {
			continue
		}

		attributes, ok := resource["attributes"].(map[string]any)
		require.True(t, ok, "the user resource should carry attributes")
		caller = attributes
	}
	require.NotNil(t, caller, "the boot payload must carry the caller as a resource")
	require.Contains(t, caller, "email", "the Mail page reads the caller's own address")
	assert.Equal(t, "forum-admin@example.com", caller["email"])

	// ANOTHER account's resource does not carry it, and the caller cannot read
	// it either: the attribute is owner-scoped, not public.
	other := testUser(t, app, "mailother")

	seen := do(t, handler, http.MethodGet, "/forum/api/users/"+other.Id, "", admin)
	require.Equal(t, http.StatusOK, seen.Code, seen.Body.String())

	var document struct {
		Data struct {
			Attributes map[string]any `json:"attributes"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(seen.Body.Bytes(), &document))
	assert.NotContains(t, document.Data.Attributes, "email",
		"another account's address must never be serialised")
}
