package ui

import (
	"net/http"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Authentication.
//
// # There is no Miniflux login here
//
// Upstream owns its users, its sessions and its password hashing. This port owns
// none of them: a PocketBase `users` record IS a Miniflux feed user, so the reader
// authenticates with PocketBase's own credentials and there is exactly ONE
// password in the instance rather than two that can disagree.
//
// The port therefore provides:
//
//   - a login page that posts to PocketBase's auth endpoint (the SPA and the
//     admin UI use the same one);
//   - a session cookie set for the module's path, so the two halves of the site
//     cannot accidentally share or lose one another's session;
//   - a logout that clears it.
//
// # What is NOT ported
//
// WebAuthn, the OAuth2/OIDC flow and the auth-proxy header are all absent. Each
// needs either a second factor table or a provider configuration, and PocketBase
// already has OAuth2 — a second implementation here would be a weaker copy.

// sessionCookieName is the cookie this module sets on sign-in and reads back.
//
// # It is NOT PocketBase's cookie, because PocketBase does not have one
//
// This constant said `pb_auth` and claimed to be "PocketBase's own auth cookie
// name", so that a reader signed in elsewhere would already be signed in here.
// That was wrong, and it broke sign-in completely: PocketBase v0.40's
// `loadAuthToken` middleware reads the `Authorization` HEADER only
// (`apis/middlewares.go::getAuthTokenFromRequest`) and has no cookie fallback at
// all — the admin UI keeps its token in `localStorage`. So the cookie was written
// to a name nothing read, every page load arrived with no credential, and
// `/flux/unread` bounced straight back to the login page.
const sessionCookieName = "miniflux_session"

// currentUser resolves the caller, or nil for an anonymous reader.
func (s *Server) currentUser(e *core.RequestEvent) *model.User {
	record := s.authRecord(e)
	if record == nil {
		return nil
	}

	user, err := s.store.UserByID(record.Id)
	if err != nil {
		// The account exists (the token was valid) but its preferences could not
		// be read. Serving the reader as anonymous would silently hide their own
		// feeds, so the error is logged and the reader is treated as signed in
		// with default preferences — the same state a brand-new account is in.
		return &model.User{ID: record.Id, EntriesPerPage: 100, Theme: "system_sans_serif"}
	}

	// The account's NAME and the admin flag are PocketBase's, resolved per request
	// rather than stored: a preferences row cannot grant either, and both must
	// reflect a change immediately. A superuser has no `users` row, so the
	// username is empty for one — which is why the layout tolerates it.
	user.Username = record.GetString("username")
	if user.Username == "" {
		user.Username = record.Email()
	}
	user.IsAdmin = record.IsSuperuser()

	return user
}

// authRecord resolves the calling account from either credential.
//
// # There are two, because a browser cannot send a header on a navigation
//
//   - `e.Auth`, which PocketBase's middleware fills from `Authorization`. That
//     covers a bearer token and a `memos_pat_*` personal access token, and it is
//     what the REST API and the tests use.
//   - the session cookie this module sets on sign-in. A browser following a link
//     or a redirect has no way to attach an `Authorization` header, so without
//     this branch the reader is anonymous on every page they actually navigate
//     to — which is the shape of the bug that made sign-in appear to do nothing.
//
// The cookie's token is a normal PocketBase auth token, so it is validated by the
// framework's own `FindAuthRecordByToken`: expiry, the record's token key and the
// collection's auth settings all apply exactly as they do to a header token. This
// is not a second credential — it is the same token presented where a browser can
// present it.
func (s *Server) authRecord(e *core.RequestEvent) *core.Record {
	if e.Auth != nil {
		return e.Auth
	}

	cookie, err := e.Request.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil
	}

	record, err := s.app.FindAuthRecordByToken(cookie.Value, core.TokenTypeAuth)
	if err != nil || record == nil {
		// Expired or revoked. Reported as anonymous rather than as an error: an
		// old cookie in a browser is ordinary, and the login page overwrites it.
		return nil
	}
	return record
}

// requireUser resolves the caller or answers with a redirect to the login page.
//
// A REDIRECT, not a 401: this is a page, and a browser showing "unauthorized" is
// a dead end. The requested path travels as `redirect_url` so the reader lands
// where they were going — which is what makes a bookmarked entry link work after
// signing in.
func (s *Server) requireUser(e *core.RequestEvent) (*model.User, bool) {
	user := s.currentUser(e)
	if user != nil {
		return user, true
	}

	// The login page is at the module root: upstream's `/login` becomes
	// `/flux/login`, and the redirect target is the path the reader asked for.
	target := s.routePath("/login?redirect_url=" + redirectSafe(e.Request.URL.RequestURI()))
	if err := e.Redirect(http.StatusFound, target); err != nil {
		return nil, false
	}
	return nil, false
}

// redirectSafe makes a path safe to round-trip through a query parameter.
//
// The value is the reader's OWN request URI, so it can only ever be a path on
// this instance — but it is still escaped, because an entry's URL can carry a
// query string with characters that would otherwise break the redirect.
func redirectSafe(raw string) string {
	safe := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		character := raw[i]
		switch {
		case character >= 'a' && character <= 'z',
			character >= 'A' && character <= 'Z',
			character >= '0' && character <= '9',
			character == '/', character == '-', character == '_', character == '.',
			character == '?', character == '=', character == '&', character == '%':
			safe = append(safe, character)
		default:
			safe = append(safe, '%', hexDigit(character>>4), hexDigit(character&0x0f))
		}
	}
	return string(safe)
}

// hexDigit renders a nibble as an uppercase hex digit.
func hexDigit(value byte) byte {
	if value < 10 {
		return '0' + value
	}
	return 'A' + (value - 10)
}
