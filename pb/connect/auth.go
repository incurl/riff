package connect

import (
	"context"
	"errors"

	"connectrpc.com/connect/v2"
	"github.com/pocketbase/pocketbase/core"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/incurl/riff/internal/ratelimit"
	"github.com/incurl/riff/pb/auth"
	v1 "github.com/incurl/riff/proto/gen/api/v1"
	"github.com/incurl/riff/proto/gen/api/v1/apiv1connect"
)

// AuthServer implements the Memos AuthService.
//
// The generated v2-style handler signatures are plain
// (context.Context, *v1.XRequest) -> (*v1.XResponse, error),
// not the v1 connect.Request[T] / connect.Response[T] wrappers.
type AuthServer struct {
	apiv1connect.UnimplementedAuthServiceHandler
	app         core.App
	rateLimiter ratelimit.Limiter
}

// NewAuthServer constructs the AuthService implementation. The
// optional rateLimiter is consulted by SignIn for the per-account
// signin_account budget (see SignIn docstring); passing nil keeps
// the previous behaviour where the in-handler counter is a no-op,
// matching the per-route RateLimit middleware's nil-is-noop contract.
func NewAuthServer(app core.App, rateLimiter ratelimit.Limiter) *AuthServer {
	return &AuthServer{app: app, rateLimiter: rateLimiter}
}

// SignIn authenticates a user and returns a token. We support
// password-based credentials only; SSO is delegated to
// IdentityProviderService (currently Unimplemented).
//
// The per-IP signin_ip budget is enforced at the route level by the
// RateLimit middleware attached in connect.Register; this handler is
// the right place for the per-submitted-username signin_account budget
// because the key is the username in the request body, which the
// middleware does not see. We Consume up front (so concurrent
// attempts cannot share one remaining unit) and Refund on success
// (so a real user typing the right password does not pay the cost).
// Both branches — user-not-found and bad-password — leave the
// Consume in place; the design requires that the counter trips
// identically for a real and a made-up username so an attacker
// cannot probe the user namespace.
func (s *AuthServer) SignIn(ctx context.Context, req *v1.SignInRequest) (*v1.SignInResponse, error) {
	pw := req.GetPasswordCredentials()
	if pw == nil {
		return s.signInWithSSO(ctx, req.GetSsoCredentials())
	}

	// Per-account budget: Consume on the submitted username, Refund
	// on success. A nil rateLimiter is the production-default
	// configuration (RIFF_RATE_LIMIT unset); the call sites are
	// silent no-ops in that case, so this code is safe to leave in.
	// When the Consume is refused, return ResourceExhausted (the
	// gRPC counterpart of HTTP 429) before any password work so the
	// server does not pay the bcrypt cost on a throttled peer.
	if s.rateLimiter != nil && pw.Username != "" {
		if dec := s.rateLimiter.Consume(ratelimit.ScopeSignInAccount, pw.Username, 1); !dec.Allowed {
			return nil, connect.NewError(connect.CodeResourceExhausted, "too many sign-in attempts for this account")
		}
	}

	rec, err := s.findByIdentity(pw.Username)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "invalid credentials")
	}

	// PocketBase v0.40 doesn't have a direct Authenticate
	// method on Record; we use the auth collection's
	// password check by attempting to call
	// app.NewAuthToken via a static auth check. The
	// simplest portable path is the dao-level check.
	if err := s.verifyPassword(rec, pw.Password); err != nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "invalid credentials")
	}

	// Successful auth: refund the per-account Consume so a real
	// user typing the right password does not consume budget.
	if s.rateLimiter != nil && pw.Username != "" {
		s.rateLimiter.Refund(ratelimit.ScopeSignInAccount, pw.Username, 1)
	}

	// THE SESSION IS MINTED THE WAY POCKETBASE MINTS ITS OWN.
	//
	// `pb/auth` is the one place a riff session is minted: it enforces the
	// superuser IP allow-list, evaluates the collection's auth rule,
	// evaluates the MFA rule, records the login's origin, sends the login
	// alert, and mints the token with the COLLECTION'S DURATION.
	//
	// The duration matters: the handler used to report 14 days while the
	// token it minted lived the collection's duration — PocketBase's default
	// is 5 days — so the client refreshed on a schedule the token did not
	// have, and an operator who set 14 days in the admin UI made the
	// constant right by accident.
	session, err := auth.Mint(auth.Request{
		App:    s.app,
		Record: rec,
		Method: auth.MethodPassword,
		HTTP:   httpRequestFromContext(ctx),
		RealIP: ClientIPFromContext(ctx),
	})
	if err != nil {
		return nil, authError(err)
	}

	return &v1.SignInResponse{
		User:                 recordToUser(rec),
		AccessToken:          session.Token,
		AccessTokenExpiresAt: timestamppb.New(session.ExpiresAt),
	}, nil
}

// SignOut terminates the caller's session.
//
// **IT LOGS THE ACCOUNT OUT EVERYWHERE.** The token key is half of the JWT
// signing key, so refreshing it invalidates EVERY token the account holds
// — the one the caller is using and every other device's.
//
// That is the framework's own mechanism for the same thing: PocketBase
// refreshes the token key when the password or the email changes
// (`core/record_model.go:1451-1455`), and the key is what makes an
// outstanding token stop verifying.
//
// The handler used to be a documented no-op, because a stateless token
// cannot be revoked — which is true of the token ALONE, and false of the
// ACCOUNT. An operator whose account was stolen could not end the
// thief's session: the control existed in the admin UI and did nothing.
func (s *AuthServer) SignOut(ctx context.Context, _ *v1.SignOutRequest) (*emptypb.Empty, error) {
	rec := CurrentUser(ctx)
	if rec == nil {
		// Nothing to end. Signing out is not an error — a client that
		// holds a token it cannot use is signed out already.
		return &emptypb.Empty{}, nil
	}

	// The token key is regenerated on the next save, and every token
	// minted before it stops verifying.
	rec.RefreshTokenKey()
	if err := s.app.Save(rec); err != nil {
		return nil, connect.NewError(connect.CodeInternal, "the session could not be ended")
	}

	return &emptypb.Empty{}, nil
}

// RefreshToken exchanges a still-valid access token for a new
// one. The current user's record is in the context (set by
// the auth interceptor).
func (s *AuthServer) RefreshToken(ctx context.Context, _ *v1.RefreshTokenRequest) (*v1.RefreshTokenResponse, error) {
	rec := CurrentUser(ctx)
	if rec == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "no valid session")
	}

	// The SAME minting path as the sign-in, so the reported expiry is the
	// token's own expiry and the auth rule still applies to a refresh.
	//
	// A refresh carries no new origin: the client is the same device it
	// was, so the origin is not recorded and the login alert is not sent
	// again. The HTTP request is still passed, because the superuser IP
	// allow-list is about the ADDRESS the token is minted from.
	session, err := auth.Mint(auth.Request{
		App:    s.app,
		Record: rec,
		Method: auth.MethodPassword,
		HTTP:   httpRequestFromContext(ctx),
		RealIP: ClientIPFromContext(ctx),
	})
	if err != nil {
		return nil, authError(err)
	}

	return &v1.RefreshTokenResponse{
		AccessToken: session.Token,
		ExpiresAt:   timestamppb.New(session.ExpiresAt),
	}, nil
}

// GetCurrentUser returns the authenticated user's info.
func (s *AuthServer) GetCurrentUser(ctx context.Context, _ *v1.GetCurrentUserRequest) (*v1.GetCurrentUserResponse, error) {
	rec := CurrentUser(ctx)
	if rec == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "no valid session")
	}
	return &v1.GetCurrentUserResponse{User: recordToUser(rec)}, nil
}

// findByIdentity locates a user record by username OR email. The
// `users` collection is searched first; a miss falls through to
// `_superusers` so the bootstrap admin (the one the SPA's
// installer creates via CreateUser on a fresh instance) can also
// sign in through the same form.
//
// Both lookups return a record whose `password` field carries
// PocketBase's own bcrypt hash, so verifyPassword works against
// either collection without further branching.
func (s *AuthServer) findByIdentity(identity string) (*core.Record, error) {
	if identity == "" {
		return nil, errors.New("identity is required")
	}
	users, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		return nil, err
	}
	rows, err := s.app.FindRecordsByFilter(users,
		"username={:id} || email={:id}", "", 1, 0,
		map[string]any{"id": identity},
	)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		return rows[0], nil
	}

	// Fall through to superusers: the bootstrap admin's identity
	// lives in the `_superusers` collection, keyed by `email`
	// (PocketBase does not have a `username` column on
	// `_superusers`).
	superusers, err := s.app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	if err != nil {
		return nil, err
	}
	rows, err = s.app.FindRecordsByFilter(superusers,
		"email={:id} && email != {:installer}", "", 1, 0,
		map[string]any{"id": identity, "installer": core.DefaultInstallerEmail},
	)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("user not found")
	}
	return rows[0], nil
}

// verifyPassword checks a password against a user's stored hash.
//
// The check is PocketBase's own: [core.Record.ValidatePassword]
// compares the plain password against the record's `password`
// field, which PocketBase hashes with bcrypt
// (core/field_password.go).
//
// The `password_hash` column this used to read is gone. It was a
// parallel bcrypt digest kept because the migration that added it
// believed PocketBase's hash was not comparable from Go. It is:
// PBKDF2 was never involved, and `ValidatePassword` is a
// first-class API for exactly this comparison.
//
// The record must be the one loaded from the database — the
// `PasswordField.Intercept` hook clears the plain value after a
// save, but it leaves the HASH in place, so a fetched record can be
// verified.
func (s *AuthServer) verifyPassword(rec *core.Record, password string) error {
	if password == "" {
		return errors.New("empty password")
	}
	if !rec.ValidatePassword(password) {
		return errors.New("invalid password")
	}
	return nil
}
