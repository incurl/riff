package ui

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/internal/clientip"
	"github.com/incurl/riff/pb/auth"
)

// The login and logout pages.
//
// The form is upstream's `login.html`, unmodified. What backs it is PocketBase's
// accounts and `pb/auth.Mint` — the one place this instance mints a session — so
// a reader who signs in here is signed in for the SPA, the wiki and the forum at
// the same time.

// csrfCookieName is the double-submit CSRF token.
//
// A login form needs CSRF protection for a different reason than a write does:
// without it, an attacker can sign a reader into the ATTACKER'S account and then
// watch what the reader does. The token travels as a readable cookie and is
// echoed in the form, which is the same double-submit the wiki and the forum use.
const csrfCookieName = "miniflux_csrf"

// loginHandler renders the login page.
func (s *Server) loginHandler(e *core.RequestEvent) error {
	// Already signed in: there is nothing to do on a login page, and rendering
	// it would invite the reader to sign in as somebody else.
	if s.currentUser(e) != nil {
		return e.Redirect(http.StatusFound, s.routePath("/unread"))
	}

	// The CSRF token AND its cookie are both minted by newView, and the form
	// reads `.csrf` from it. Minting a second one here would send TWO
	// `Set-Cookie: miniflux_csrf` headers: the browser keeps the last and the form
	// field would carry the first, so the double submit could never match. The
	// httptest-based suite would not notice, because it reads the first cookie.
	view := s.newView(e, nil)
	view.Set("redirectURL", redirectSafe(loginRedirectTarget(e)))
	// The form's zero value, so the template's value attributes render empty.
	view.Set("form", map[string]string{"Username": "", "Password": ""})

	return view.render("login")
}

// loginSubmit authenticates a form post.
func (s *Server) loginSubmit(e *core.RequestEvent) error {
	if err := e.Request.ParseForm(); err != nil {
		return e.BadRequestError("invalid form", nil)
	}

	// The double-submit check, before the password: a request that failed CSRF
	// must not be answered differently for a right and a wrong password.
	if !csrfMatches(e, e.Request.PostFormValue("csrf")) {
		return s.renderLoginError(e, "invalid CSRF token", e.Request.PostFormValue("redirect_url"), e.Request.PostFormValue("username"))
	}

	identifier := strings.TrimSpace(e.Request.PostFormValue("username"))
	password := e.Request.PostFormValue("password")
	redirectTo := e.Request.PostFormValue("redirect_url")

	record, err := s.findUserByIdentifier(identifier)
	if err != nil {
		// The SAME message for an unknown account and a wrong password: telling
		// them apart is a user-enumeration oracle, and this form is public.
		return s.renderLoginError(e, "Invalid username or password.", redirectTo, identifier)
	}

	if !record.ValidatePassword(password) {
		return s.renderLoginError(e, "Invalid username or password.", redirectTo, identifier)
	}

	// The session is minted through pb/auth, which applies the collection's auth
	// rule, the MFA rule, the login alert and the superuser IP allow-list — the
	// things a hand-rolled token would silently skip.
	session, mintErr := auth.Mint(auth.Request{
		App:    e.App,
		Record: record,
		Method: auth.MethodPassword,
		HTTP:   e.Request,
		RealIP: clientip.ClientIP(e),
	})
	if mintErr != nil {
		return s.renderLoginError(e, "Unable to sign in.", redirectTo, identifier)
	}

	s.setSessionCookie(e, session.Token, session.ExpiresAt)

	if redirectTo == "" || !strings.HasPrefix(redirectTo, "/") {
		redirectTo = s.routePath("/unread")
	}
	return e.Redirect(http.StatusFound, redirectTo)
}

// logoutHandler clears the session.
func (s *Server) logoutHandler(e *core.RequestEvent) error {
	// The Path must be the one the cookie was SET with, or the browser treats
	// this as a different cookie: it would store an empty `/` cookie beside the
	// real `/flux/` one and leave the reader signed in.
	e.SetCookie(&http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     s.routePath("/"),
		HttpOnly: true,
		Secure:   isSecureRequest(e),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	return e.Redirect(http.StatusFound, s.routePath("/login"))
}

// renderLoginError re-renders the login page with a message.
//
// It is a 200 rather than a 401 on purpose: the page is a FORM, and a browser
// showing an error page would lose what the reader typed. The message is what
// tells them it failed.
func (s *Server) renderLoginError(e *core.RequestEvent, message, redirectTo, username string) error {
	// Same rule as loginHandler: newView owns the token and its cookie. A second
	// mint here would leave the form carrying a token the browser does not hold,
	// so the reader's NEXT attempt would fail on the double submit.
	view := s.newView(e, nil)
	view.Set("redirectURL", redirectSafe(redirectTo))
	view.Set("errorMessage", message)
	view.Set("form", map[string]string{"Username": username, "Password": ""})

	return view.render("login")
}

// findUserByIdentifier resolves a username or an email to an account.
//
// Both are accepted because a reader expects to type either, and the collection
// holds both. The password is NOT checked here; the caller does that so the two
// failure modes share one message.
func (s *Server) findUserByIdentifier(identifier string) (*core.Record, error) {
	if identifier == "" {
		return nil, errors.New("miniflux: empty identifier")
	}

	record, err := s.app.FindAuthRecordByEmail("users", identifier)
	if err == nil {
		return record, nil
	}

	record, err = s.app.FindFirstRecordByData("users", "username", identifier)
	if err != nil {
		return nil, errors.New("miniflux: no such account")
	}
	return record, nil
}

// setSessionCookie stores the access token.
//
// `Path` is the MODULE's root, not "/": the cookie exists only so this reader's
// pages can be authorised, and nothing outside `/flux/` reads it — PocketBase has
// no cookie auth (see sessionCookieName). Quoting it to the whole host would send
// the token to the SPA and the admin UI on every request for no benefit.
func (s *Server) setSessionCookie(e *core.RequestEvent, token string, expiresAt time.Time) {
	e.SetCookie(&http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     s.routePath("/"),
		HttpOnly: true,
		Secure:   isSecureRequest(e),
		SameSite: http.SameSiteLaxMode,
		Expires:  expiresAt,
	})
}

// setCSRFCookie stores the double-submit token.
//
// It is NOT HttpOnly by design: the FORM has to read it to echo it, which is
// exactly what makes the double submit work — an attacker's page can send the
// cookie but cannot read it to fill the field.
func (*Server) setCSRFCookie(e *core.RequestEvent, token string) {
	e.SetCookie(&http.Cookie{
		Name:     csrfCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: false,
		Secure:   isSecureRequest(e),
		SameSite: http.SameSiteLaxMode,
	})
}

// csrfMatches reports whether the submitted token matches the cookie.
func csrfMatches(e *core.RequestEvent, submitted string) bool {
	cookie, err := e.Request.Cookie(csrfCookieName)
	if err != nil || cookie.Value == "" || submitted == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(submitted)) == 1
}

// loginRedirectTarget returns where the reader was going, or the unread list.
func loginRedirectTarget(e *core.RequestEvent) string {
	target := e.Request.URL.Query().Get("redirect_url")
	if target == "" || !strings.HasPrefix(target, "/") {
		return ""
	}
	return target
}

// isSecureRequest reports whether the request arrived over HTTPS.
//
// A cookie marked Secure over plain HTTP is silently DROPPED by the browser,
// which would make sign-in appear to succeed and then not be signed in — so the
// flag follows the actual scheme, including a proxy's forwarded one.
func isSecureRequest(e *core.RequestEvent) bool {
	if e.Request.TLS != nil {
		return true
	}
	return strings.EqualFold(e.Request.Header.Get("X-Forwarded-Proto"), "https")
}

// newCSRFToken returns a fresh CSRF token.
func newCSRFToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", errors.Wrap(err, "miniflux: could not generate a CSRF token")
	}
	return hex.EncodeToString(buffer), nil
}
