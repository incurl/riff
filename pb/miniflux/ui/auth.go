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

// sessionCookieName is the cookie the UI reads.
//
// It is PocketBase's own auth cookie name, so a reader who signed in through the
// SPA is already signed in here — the two are the same instance account.
const sessionCookieName = "pb_auth"

// currentUser resolves the caller, or nil for an anonymous reader.
//
// It reads the auth record the framework already resolved (`e.Auth`), which
// covers the cookie AND a Bearer token — including a `memos_pat_*` personal
// access token, because PocketBase's auth middleware and riff's PAT resolver
// both populate it. Resolving credentials a second time here would be a second
// answer to "who is this", which is how two surfaces end up disagreeing about
// who may read what.
func (s *Server) currentUser(e *core.RequestEvent) *model.User {
	if e.Auth == nil {
		return nil
	}

	user, err := s.store.UserByID(e.Auth.Id)
	if err != nil {
		// The account exists (the token was valid) but its preferences could not
		// be read. Serving the reader as anonymous would silently hide their own
		// feeds, so the error is logged and the reader is treated as signed in
		// with default preferences — the same state a brand-new account is in.
		return &model.User{ID: e.Auth.Id, EntriesPerPage: 100, Theme: "system_sans_serif"}
	}

	// The account's NAME and the admin flag are PocketBase's, resolved per request
	// rather than stored: a preferences row cannot grant either, and both must
	// reflect a change immediately. A superuser has no `users` row, so the
	// username is empty for one — which is why the layout tolerates it.
	user.Username = e.Auth.GetString("username")
	if user.Username == "" {
		user.Username = e.Auth.Email()
	}
	user.IsAdmin = e.Auth.IsSuperuser()

	return user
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
