package api

import (
	"net/http"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/internal/pattoken"
	"github.com/incurl/riff/pb/miniflux/model"
)

// Authentication.
//
// # Three credentials, one account
//
// A Miniflux client sends one of two things, and neither is a PocketBase
// token:
//
//	Authorization: Basic <base64(username:password)>
//	X-Auth-Token: <api key>
//
// Both are honoured here, because a client that cannot authenticate is not a
// client. They are resolved onto the SAME PocketBase `users` record as a bearer
// token, so a reader who signed in to the SPA, one who sends basic auth, and one
// who sends an API key are the same account with the same feeds — there is one
// set of credentials in the instance, not three that can disagree.
//
// # Why basic auth is not a downgrade
//
// It looks like a second password path, but it is the same password: the record
// is found by the same identifier rules the reader's login form uses, and
// `Record.ValidatePassword` is the same comparison. What it does NOT do is mint
// a session — basic auth is presented on every request, so there is nothing to
// mint. `pb/auth.Mint` is still the only thing that creates a token, which is
// why the API has no session of its own to keep in step with anything.

// caller is who an API request is from.
type caller struct {
	// Record is the PocketBase account. Never nil for an authenticated request.
	Record *core.Record
	// User is the account's Miniflux preferences, resolved once per request.
	User *model.User
}

// userID is the account's id.
func (c *caller) userID() string { return c.Record.Id }

// isAdmin reports whether the account is a PocketBase superuser.
func (c *caller) isAdmin() bool { return c.Record != nil && c.Record.IsSuperuser() }

// authenticate resolves the caller, or nil.
//
// The order matters: the framework's own resolution first (it covers a bearer
// token, a `memos_pat_*` PAT and the session cookie, and it is the one the rest
// of the instance already trusts), then the two spellings a Miniflux client uses.
func (s *Server) authenticate(e *core.RequestEvent) *caller {
	record := s.resolveRecord(e)
	if record == nil {
		return nil
	}

	user := s.userFor(record)
	return &caller{Record: record, User: user}
}

// resolveRecord finds the PocketBase record behind the request's credentials.
func (s *Server) resolveRecord(e *core.RequestEvent) *core.Record {
	// 1. What the framework already resolved.
	if e.Auth != nil {
		return e.Auth
	}

	// 2. Basic auth — the spelling every Miniflux client supports.
	if username, password, ok := e.Request.BasicAuth(); ok {
		return s.recordFromPassword(username, password)
	}

	// 3. `X-Auth-Token` — a personal access token.
	//
	// It is accepted on its own header as well as on `Authorization: Bearer`
	// because that is the header Miniflux's own clients send, and a client that
	// sends its key where upstream expects it must not be asked to move it.
	if raw := strings.TrimSpace(e.Request.Header.Get("X-Auth-Token")); raw != "" {
		record, err := pattoken.Verify(s.app, raw)
		if err == nil {
			return record
		}
		return nil
	}

	return nil
}

// recordFromPassword verifies an identifier and password against the accounts.
func (s *Server) recordFromPassword(identifier, password string) *core.Record {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" || password == "" {
		return nil
	}

	record, err := s.app.FindAuthRecordByEmail("users", identifier)
	if err != nil {
		record, err = s.app.FindFirstRecordByData("users", "username", identifier)
		if err != nil {
			return nil
		}
	}

	if !record.ValidatePassword(password) {
		return nil
	}
	return record
}

// userFor resolves an account's preferences, with the account's own name and
// admin flag attached.
//
// A missing preferences row is NOT an error: it is the state every brand-new
// account is in, and the UI reads the same way (`ui.currentUser`).
func (s *Server) userFor(record *core.Record) *model.User {
	user, err := s.store.UserPreferences(record.Id)
	if err != nil || user == nil {
		user = &model.User{ID: record.Id, EntriesPerPage: 100, Theme: "system_sans_serif"}
	}

	user.Username = record.GetString("username")
	if user.Username == "" {
		user.Username = record.Email()
	}
	user.IsAdmin = record.IsSuperuser()

	return user
}

// requireCaller resolves the caller or writes a 401.
func (s *Server) requireCaller(e *core.RequestEvent) (*caller, bool) {
	c := s.authenticate(e)
	if c != nil {
		return c, true
	}

	// The `WWW-Authenticate` header is what makes a client prompt for
	// credentials instead of showing a bare error, and it names the scheme the
	// client can actually use.
	e.Response.Header().Set("WWW-Authenticate", `Basic realm="Miniflux"`)
	s.writeError(e, http.StatusUnauthorized, "access unauthorized")
	return nil, false
}

// requireAdmin resolves the caller, requiring a superuser.
//
// Upstream gates its user-management endpoints on `request.UserIsAdmin()`. The
// port asks PocketBase the same question, so an account either administers the
// instance or does not — there is no second admin flag to keep in step.
func (s *Server) requireAdmin(e *core.RequestEvent) (*caller, bool) {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil, false
	}
	if !c.isAdmin() {
		s.writeError(e, http.StatusForbidden, "access forbidden")
		return nil, false
	}
	return c, true
}
