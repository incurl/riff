package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"

	_ "github.com/incurl/riff/pb/migrations"
)

// The session minting.
//
// PocketBase's `apis.RecordAuthResponse` is not one thing: it enforces the
// superuser IP allow-list, evaluates the collection's auth rule, runs the
// MFA check, records the login's origin, sends the login alert, and mints
// the token with the collection's duration.
//
// Every riff login path used to hand-mint instead, so each of those
// features was inert — and an operator's switch did nothing.

// newTestApp boots a PocketBase app with the migrations applied.
func newTestApp(t *testing.T) core.App {
	t.Helper()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "pb_auth_test",
	})
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	require.NoError(t, app.Bootstrap())
	testutil.DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations())

	return app
}

// seedUser creates an account with the given username.
func seedUser(t *testing.T, app core.App, username string) *core.Record {
	t.Helper()

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	record := core.NewRecord(users)
	record.Set("username", username)
	record.Set("email", username+"@example.test")
	record.SetPassword("password12345")
	require.NoError(t, app.Save(record))

	return record
}

// TestMint_TheExpiryIsTheCollectionsDuration pins the expiry.
//
// The handlers reported 14 days while the token they minted lived the
// collection's duration — PocketBase's default is 5 days — so the client
// refreshed on a schedule the token did not have, and an operator who set
// 14 days in the admin UI made the constant right by accident.
func TestMint_TheExpiryIsTheCollectionsDuration(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "duration")

	session, err := Mint(Request{App: app, Record: record, Method: MethodPassword})
	require.NoError(t, err)

	collection := record.Collection()
	expected := time.Now().Add(collection.AuthToken.DurationTime())

	// A generous window: the point is that the reported expiry is the
	// COLLECTION'S duration and not a constant.
	assert.WithinDuration(t, expected, session.ExpiresAt, 30*time.Second,
		"the reported expiry must be the collection's duration")
	assert.NotEqual(t, 14*24*time.Hour, collection.AuthToken.DurationTime(),
		"the collection's duration is not the constant the handlers used")
}

// TestMint_TheAuthRuleIsEnforced pins that the collection's auth rule is
// NOT inert.
//
// Setting `authRule = "verified = true"` in the admin UI blocked
// PocketBase's native auth endpoint and changed nothing in riff. A switch
// that does nothing is the same class as the dead forum controls.
func TestMint_TheAuthRuleIsEnforced(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "ruled")

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	// The rule refuses every account that is not verified.
	rule := "verified = true"
	users.AuthRule = &rule
	require.NoError(t, app.Save(users))

	_, err = Mint(Request{App: app, Record: record, Method: MethodPassword})
	require.Error(t, err, "the auth rule must refuse the sign-in")

	var authErr *Error
	require.ErrorAs(t, err, &authErr)
	assert.Equal(t, CodeForbidden, authErr.Code,
		"a rule that refuses the account is a refusal, not a failed authentication")
}

// TestMint_TheAuthRuleLetsAMatchingAccountThrough pins that the rule is
// evaluated, not merely refused: an account that satisfies it signs in.
func TestMint_TheAuthRuleLetsAMatchingAccountThrough(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "ruledok")

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	rule := "verified = true"
	users.AuthRule = &rule
	require.NoError(t, app.Save(users))

	// The account satisfies the rule.
	record.Set("verified", true)
	require.NoError(t, app.Save(record))

	session, err := Mint(Request{App: app, Record: record, Method: MethodPassword})
	require.NoError(t, err)
	assert.NotEmpty(t, session.Token)
}

// TestMint_TheSuperuserIPAllowListIsEnforced pins that
// `Settings.SuperuserIPs` is the switch an operator expects it to be.
//
// The framework enforces it at mint time, so a superuser token cannot be
// minted from an address the operator has not allowed.
func TestMint_TheSuperuserIPAllowListIsEnforced(t *testing.T) {
	app := newTestApp(t)

	superusers, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	require.NoError(t, err)

	record := core.NewRecord(superusers)
	record.Set("email", "super@example.test")
	record.SetPassword("password12345")
	require.NoError(t, app.Save(record))

	settings, err := app.Settings().Clone()
	require.NoError(t, err)
	settings.SuperuserIPs = []string{"10.0.0.1"}
	require.NoError(t, app.Save(settings))

	// From an address that is not allowed.
	_, err = Mint(Request{
		App:    app,
		Record: record,
		Method: MethodPassword,
		RealIP: "192.168.1.50",
	})
	require.Error(t, err, "the superuser IP allow-list must be enforced")

	var authErr *Error
	require.ErrorAs(t, err, &authErr)
	assert.Equal(t, CodeForbidden, authErr.Code)

	// From an address that is allowed.
	session, err := Mint(Request{
		App:    app,
		Record: record,
		Method: MethodPassword,
		RealIP: "10.0.0.1",
	})
	require.NoError(t, err)
	assert.NotEmpty(t, session.Token)
}

// TestMint_TheSuperuserIPAllowListAcceptsASubnet pins that a CIDR entry is
// honoured, the way the framework's own allow-list is.
func TestMint_TheSuperuserIPAllowListAcceptsASubnet(t *testing.T) {
	app := newTestApp(t)

	superusers, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	require.NoError(t, err)

	record := core.NewRecord(superusers)
	record.Set("email", "subnet@example.test")
	record.SetPassword("password12345")
	require.NoError(t, app.Save(record))

	settings, err := app.Settings().Clone()
	require.NoError(t, err)
	settings.SuperuserIPs = []string{"192.168.1.0/24"}
	require.NoError(t, app.Save(settings))

	session, err := Mint(Request{
		App:    app,
		Record: record,
		Method: MethodPassword,
		RealIP: "192.168.1.77",
	})
	require.NoError(t, err, "an address inside the allowed subnet must be allowed")
	assert.NotEmpty(t, session.Token)
}

// TestMint_TheLoginOriginIsRecorded pins that the login's origin is
// recorded.
//
// `_authOrigins` was written only by the framework's own auth response, so
// it was never written here — and the collection's login alert, which is
// what tells an account about a NEW device, was never sent.
func TestMint_TheLoginOriginIsRecorded(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "origin")

	request := httptest.NewRequest(http.MethodPost, "/api/collections/users/auth-with-password", nil)
	request.Header.Set("User-Agent", "riff-test-agent")
	request.RemoteAddr = "203.0.113.7:41234"

	_, err := Mint(Request{
		App:    app,
		Record: record,
		Method: MethodPassword,
		HTTP:   request,
		RealIP: "203.0.113.7",
	})
	require.NoError(t, err)

	origins, err := app.FindAllAuthOriginsByRecord(record)
	require.NoError(t, err)
	require.Len(t, origins, 1, "the login's origin must be recorded")
	assert.Equal(t, record.Id, origins[0].RecordRef())
}

// TestMint_TheOriginIsNotRecordedForARefusedSignIn pins that a refused
// sign-in leaves nothing behind.
//
// An origin row for a sign-in that never happened would report a device the
// account never used.
func TestMint_TheOriginIsNotRecordedForARefusedSignIn(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "refused")

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)
	rule := "verified = true"
	users.AuthRule = &rule
	require.NoError(t, app.Save(users))

	request := httptest.NewRequest(http.MethodPost, "/api/collections/users/auth-with-password", nil)
	request.RemoteAddr = "203.0.113.8:41234"

	_, err = Mint(Request{
		App:    app,
		Record: record,
		Method: MethodPassword,
		HTTP:   request,
		RealIP: "203.0.113.8",
	})
	require.Error(t, err)

	origins, err := app.FindAllAuthOriginsByRecord(record)
	require.NoError(t, err)
	assert.Empty(t, origins, "a refused sign-in must leave no origin behind")
}

// TestMint_TheMFARuleIsEvaluated pins that a collection whose MFA rule
// matches REFUSES the sign-in.
//
// The MFA check itself is not ported — it needs a screen — but the rule is
// evaluated, so an operator who turned MFA on is told the control is
// unreachable instead of being left unprotected.
func TestMint_TheMFARuleIsEvaluated(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "mfa")

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	users.MFA.Enabled = true
	// PocketBase refuses to enable MFA with fewer than two auth methods
	// (`core/collection_model_auth_options.go:188-200`), so a second one
	// is enabled to make the configuration valid.
	users.OTP.Enabled = true
	require.NoError(t, app.Save(users))

	_, err = Mint(Request{App: app, Record: record, Method: MethodPassword})
	require.Error(t, err, "a sign-in that needs a second factor must be refused")

	var authErr *Error
	require.ErrorAs(t, err, &authErr)
	assert.Equal(t, CodeMFARequired, authErr.Code)
	assert.Contains(t, authErr.Message, "second factor",
		"the refusal must name the missing screen")
}

// TestMint_AMFADisabledCollectionSignsIn pins that MFA does not refuse
// when the collection has not turned it on.
func TestMint_AMFADisabledCollectionSignsIn(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "nomfa")

	session, err := Mint(Request{App: app, Record: record, Method: MethodPassword})
	require.NoError(t, err)
	assert.NotEmpty(t, session.Token)
}

// TestMint_AMethodlessSignInSkipsTheMFACheck pins the framework's own rule:
// an empty method means "no MFA and no alert".
func TestMint_AMethodlessSignInSkipsTheMFACheck(t *testing.T) {
	app := newTestApp(t)
	record := seedUser(t, app, "nomethod")

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)
	users.MFA.Enabled = true
	users.OTP.Enabled = true
	require.NoError(t, app.Save(users))

	session, err := Mint(Request{App: app, Record: record})
	require.NoError(t, err)
	assert.NotEmpty(t, session.Token)
}
