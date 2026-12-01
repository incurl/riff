package connect

import (
	"context"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The sign-out ends the account's sessions.
//
// The handler used to be a documented no-op, on the grounds that a
// stateless token cannot be revoked. That is true of the token ALONE and
// false of the ACCOUNT: the token key is half of the JWT signing key, so
// refreshing it invalidates every token the account holds.
//
// An operator whose account was stolen could not end the thief's session:
// the control existed in the admin UI and did nothing.

// TestSignOut_TheTokensStopVerifying pins that signing out ends EVERY
// session the account holds — the caller's and every other device's.
func TestSignOut_TheTokensStopVerifying(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	user := newUser(t, app, "signout")

	// Two sessions: the caller's and another device's.
	callerToken, err := user.NewAuthToken()
	require.NoError(t, err)
	otherToken, err := user.NewAuthToken()
	require.NoError(t, err)

	// Both verify before the sign-out.
	_, err = app.FindAuthRecordByToken(callerToken, core.TokenTypeAuth)
	require.NoError(t, err, "the caller's token must verify before the sign-out")
	_, err = app.FindAuthRecordByToken(otherToken, core.TokenTypeAuth)
	require.NoError(t, err, "the other device's token must verify before the sign-out")

	_, err = srv.SignOut(withViewer(context.Background(), user), nil)
	require.NoError(t, err)

	// And neither verifies after it.
	_, err = app.FindAuthRecordByToken(callerToken, core.TokenTypeAuth)
	assert.Error(t, err, "the caller's own token must stop verifying")

	_, err = app.FindAuthRecordByToken(otherToken, core.TokenTypeAuth)
	assert.Error(t, err, "the other device's token must stop verifying too")
}

// TestSignOut_AnAnonymousCallerIsSignedOutAlready pins that signing out
// without a session is not an error.
//
// A client that holds a token it cannot use is signed out already, and
// answering an error would make the client report a failure for something
// it wanted anyway.
func TestSignOut_AnAnonymousCallerIsSignedOutAlready(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	_, err := srv.SignOut(context.Background(), nil)
	require.NoError(t, err)
}

// TestSignOut_TheAccountKeepsItsOtherState pins that signing out does not
// disturb the account itself.
//
// Only the token key is refreshed: the account's name, its email and its
// groups are untouched, so a sign-out is not a destructive operation.
func TestSignOut_TheAccountKeepsItsOtherState(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	user := newUser(t, app, "signoutkeeps")
	before := user.GetString("username")

	_, err := srv.SignOut(withViewer(context.Background(), user), nil)
	require.NoError(t, err)

	reloaded, err := app.FindRecordById("users", user.Id)
	require.NoError(t, err)
	assert.Equal(t, before, reloaded.GetString("username"), "the account must survive the sign-out")
	assert.True(t, reloaded.ValidatePassword("passw0rd!"), "the password must survive the sign-out")
}
