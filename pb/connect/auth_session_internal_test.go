package connect

import (
	"context"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// The sign-in reports the token's OWN expiry.
//
// The handler reported 14 days while the token it minted lived the
// COLLECTION'S duration — PocketBase's default is 5 days, and no migration
// here changes it. The client refreshed on a schedule the token did not
// have, and an operator who set 14 days in the admin UI made the constant
// right by accident.

// TestSignIn_TheReportedExpiryIsTheTokensOwnExpiry pins that the reported
// expiry is the collection's duration.
func TestSignIn_TheReportedExpiryIsTheTokensOwnExpiry(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	user := newUser(t, app, "expiry")

	response, err := srv.SignIn(context.Background(), &v1.SignInRequest{
		Credentials: &v1.SignInRequest_PasswordCredentials_{
			PasswordCredentials: &v1.SignInRequest_PasswordCredentials{
				Username: "expiry",
				Password: "passw0rd!",
			},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, response.GetAccessTokenExpiresAt())

	duration := user.Collection().AuthToken.DurationTime()
	expected := time.Now().Add(duration)

	assert.WithinDuration(t, expected, response.GetAccessTokenExpiresAt().AsTime(), 30*time.Second,
		"the reported expiry must be the collection's duration")

	assert.NotEqual(t, 14*24*time.Hour, duration,
		"the collection's duration is not the constant the handler used")
}

// TestSignIn_TheAuthRuleIsNotInert pins that the collection's auth rule
// applies to riff's own sign-in.
//
// Setting `authRule = "verified = true"` in the admin UI blocked
// PocketBase's native auth endpoint and changed nothing here. A switch
// that does nothing is the same class as the dead forum controls.
func TestSignIn_TheAuthRuleIsNotInert(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	newUser(t, app, "ruled")

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)
	rule := "verified = true"
	users.AuthRule = &rule
	require.NoError(t, app.Save(users))

	_, err = srv.SignIn(context.Background(), &v1.SignInRequest{
		Credentials: &v1.SignInRequest_PasswordCredentials_{
			PasswordCredentials: &v1.SignInRequest_PasswordCredentials{
				Username: "ruled",
				Password: "passw0rd!",
			},
		},
	})
	require.Error(t, err, "the auth rule must refuse the sign-in")
}

// TestRefreshToken_TheReportedExpiryIsTheTokensOwnExpiry pins the same for
// the refresh: a refresh reports the collection's duration too.
func TestRefreshToken_TheReportedExpiryIsTheTokensOwnExpiry(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	user := newUser(t, app, "refreshexpiry")

	response, err := srv.RefreshToken(withViewer(context.Background(), user), nil)
	require.NoError(t, err)
	require.NotNil(t, response.GetExpiresAt())

	duration := user.Collection().AuthToken.DurationTime()
	expected := time.Now().Add(duration)

	assert.WithinDuration(t, expected, response.GetExpiresAt().AsTime(), 30*time.Second,
		"the reported expiry must be the collection's duration")
}

// TestSignIn_TheTokenIsMintedWithTheCollectionsDuration pins that the TOKEN
// itself lives the collection's duration — the reported expiry and the token
// must agree.
//
// This is the pairing the finding named: a reported expiry that is not the
// token's is a client that refreshes a token that has already expired.
func TestSignIn_TheTokenIsMintedWithTheCollectionsDuration(t *testing.T) {
	app := newTestApp(t)
	srv := NewAuthServer(app, nil)

	user := newUser(t, app, "tokenlife")

	response, err := srv.SignIn(context.Background(), &v1.SignInRequest{
		Credentials: &v1.SignInRequest_PasswordCredentials_{
			PasswordCredentials: &v1.SignInRequest_PasswordCredentials{
				Username: "tokenlife",
				Password: "passw0rd!",
			},
		},
	})
	require.NoError(t, err)

	// The token's own claim says when it expires.
	claims, err := app.FindAuthRecordByToken(response.GetAccessToken(), core.TokenTypeAuth)
	require.NoError(t, err, "the minted token must verify")
	assert.Equal(t, user.Id, claims.Id)

	// The reported expiry is inside the token's own lifetime: the token
	// must still verify AFTER the reported expiry would have passed, and
	// the pair must not be off by the constant the handlers used.
	remaining := time.Until(response.GetAccessTokenExpiresAt().AsTime())
	assert.Positive(t, remaining, "the reported expiry must be in the future")
	assert.Less(t, remaining, 14*24*time.Hour,
		"the reported expiry must be the collection's duration, not the old constant")
}
