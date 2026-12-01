package auth

import (
	"database/sql"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/mails"
	"github.com/pocketbase/pocketbase/tools/search"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/pkg/errors"
)

// Method names the authentication method a session was minted with.
//
// It is PocketBase's own vocabulary, and it is what the MFA check and the
// login alert read: the alert says "signed in with a password" and the MFA
// rule can require a second factor for that method only.
const (
	// MethodPassword is a password sign-in.
	MethodPassword = "password"
	// MethodOAuth2 is a federated sign-in through an OAuth2 provider.
	MethodOAuth2 = "oauth2"
	// MethodOTP is a one-time-password sign-in.
	MethodOTP = "otp"
)

// Request is what a caller knows about the sign-in it is minting a session
// for.
//
// It is the surface the Connect handlers, the forum and the wiki all have:
// the account, the method, and — where the caller has one — the HTTP
// request the sign-in came in on.
type Request struct {
	// App is the PocketBase app.
	App core.App

	// Record is the account being signed in.
	Record *core.Record

	// Method is the authentication method (see the Method* constants).
	//
	// An empty method means "no MFA and no alert": the framework's own
	// `RecordAuthResponse` treats an empty method the same way.
	Method string

	// HTTP is the request the sign-in came in on, when there is one.
	//
	// It is needed for the origin fingerprint (the IP and the user agent),
	// for the superuser IP allow-list, and for the alert's own text. It
	// may be nil — a token refresh has no new origin.
	HTTP *http.Request

	// RealIP overrides the address the origin fingerprint is computed
	// from. It is the caller's answer when the HTTP request's own
	// address is not the client's — behind a reverse proxy it is not.
	//
	// An empty value means "use the request's own address".
	RealIP string
}

// Session is a minted session.
type Session struct {
	// Token is the access token.
	Token string

	// ExpiresAt is when the token expires.
	//
	// It is the COLLECTION'S duration — the same one the token was minted
	// with — so a client that refreshes on this schedule refreshes a token
	// that is still alive.
	ExpiresAt time.Time
}

// Error is the failure of a sign-in.
//
// It is the framework's own error taxonomy, so the callers can map it onto
// their own protocol without re-deciding what each failure means.
type Error struct {
	// Code is the connect/gRPC code the failure maps onto.
	Code Code

	// Message is what the reader is told.
	Message string

	// Err is the underlying cause, if any.
	Err error
}

// Code is a sign-in failure's code.
type Code int

const (
	// CodeFailed is a failed authentication.
	CodeFailed Code = iota
	// CodeForbidden is an account that may not sign in right now.
	CodeForbidden
	// CodeMFARequired is an account that needs a second factor.
	CodeMFARequired
	// CodeInternal is a failure of the server, not of the caller.
	CodeInternal
)

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

// Unwrap returns the underlying cause.
func (e *Error) Unwrap() error { return e.Err }

// Mint signs an account in and returns the session.
//
// It is the ONE place a riff session is minted, and it does what
// PocketBase's own `apis.RecordAuthResponse` does:
//
//   - the SUPERUSER IP ALLOW-LIST is enforced, so `Settings.SuperuserIPs`
//     is the switch an operator expects it to be;
//   - the collection's AUTH RULE is evaluated, so `authRule = "verified =
//     true"` blocks the sign-in instead of being inert;
//   - the MFA rule is evaluated, and a sign-in that needs a second factor
//     is REFUSED rather than minting a token that skips it;
//   - the login's ORIGIN is recorded and the collection's login ALERT is
//     sent, so `_authOrigins` is populated and a new device is reported;
//   - the token is minted with the COLLECTION'S DURATION, and the expiry
//     reported is that same duration.
//
// The order matters: the cheap checks (IP, rule, MFA) come before the
// token is minted, so a refused sign-in leaves nothing behind.
func Mint(req Request) (*Session, error) {
	if req.App == nil {
		return nil, &Error{Code: CodeInternal, Message: "auth: nil app"}
	}
	if req.Record == nil {
		return nil, &Error{Code: CodeFailed, Message: "invalid credentials"}
	}

	record := req.Record

	// THE SUPERUSER IP ALLOW-LIST.
	//
	// PocketBase enforces it at mint time, so a superuser token cannot be
	// minted from an address the operator has not allowed. A skipped check
	// means an operator who restricted the superuser's addresses believes
	// the restriction holds.
	if record.IsSuperuser() {
		allowed := req.App.Settings().SuperuserIPs
		if len(allowed) > 0 && !ipInList(allowed, req.clientIP()) {
			return nil, &Error{
				Code:    CodeForbidden,
				Message: "superuser IP is not whitelisted",
			}
		}
	}

	// THE COLLECTION'S AUTH RULE.
	//
	// The rule is evaluated with the REQUEST's auth — which is empty at
	// sign-in time — exactly as the framework evaluates it
	// (`apis.RecordAuthResponse` → `e.RequestInfo()`).
	//
	// **THE ACCOUNT IS NOT THE REQUEST'S AUTH.** The rule asks whether the
	// account may sign in, and it asks it about the account's OWN row: a
	// rule of `verified = true` reads the account's `verified` column. So
	// putting the account into the request's auth would make the rule
	// compare the account against ITSELF, and every rule would match.
	//
	// An empty rule is "everybody" and a nil rule is "superusers only" —
	// both are the framework's own meanings, and `CanAccessRecord` applies
	// them.
	info := &core.RequestInfo{
		Query:   map[string]string{},
		Headers: map[string]string{},
		Body:    map[string]any{},
		Method:  http.MethodPost,
	}

	// The rule is read off the collection as it is NOW, not off the one the
	// record was loaded with.
	//
	// A record carries the collection it was loaded with, and an operator
	// who just changed the rule in the admin UI has changed the collection
	// in the database — the record's own copy still carries the OLD rule.
	// Reading the stale copy would evaluate the rule the operator
	// replaced.
	collection, err := req.App.FindCollectionByNameOrId(record.Collection().Name)
	if err != nil {
		return nil, &Error{
			Code:    CodeInternal,
			Message: "the account's collection could not be read",
			Err:     err,
		}
	}

	ok, err := req.App.CanAccessRecord(record, info, collection.AuthRule)
	if err != nil {
		return nil, &Error{
			Code:    CodeForbidden,
			Message: "the account does not satisfy the collection's sign-in requirements",
			Err:     err,
		}
	}
	if !ok {
		return nil, &Error{
			Code:    CodeForbidden,
			Message: "the account does not satisfy the collection's sign-in requirements",
		}
	}

	// THE MFA RULE.
	//
	// The check is not ported — it needs a screen, and no riff front end
	// has one — but the RULE is evaluated, so a collection that requires a
	// second factor REFUSES the sign-in rather than minting a token that
	// skips it. An operator who turned MFA on is told the control is
	// unreachable instead of being left unprotected.
	if mfaRequired(req) {
		return nil, &Error{
			Code:    CodeMFARequired,
			Message: "this account requires a second factor, and no screen collects one",
		}
	}

	// THE TOKEN, WITH THE COLLECTION'S DURATION.
	token, err := record.NewAuthToken()
	if err != nil {
		return nil, &Error{
			Code:    CodeInternal,
			Message: "the session token could not be minted",
			Err:     err,
		}
	}

	duration := record.Collection().AuthToken.DurationTime()
	if duration <= 0 {
		// The framework's own default, so a collection with no duration
		// configured does not mint a token that never expires.
		duration = defaultTokenDuration
	}

	// THE LOGIN ORIGIN AND THE ALERT.
	//
	// The origin is recorded AFTER the token is minted, because a refused
	// sign-in must leave nothing behind: an origin row for a sign-in that
	// never happened would report a device the account never used.
	if err := recordOrigin(req); err != nil {
		// A failure to record the origin is not a failure to sign in:
		// the framework logs it and carries on.
		req.App.Logger().Warn("auth: the login origin could not be recorded", "error", err.Error())
	}

	return &Session{
		Token:     token,
		ExpiresAt: time.Now().Add(duration),
	}, nil
}

// defaultTokenDuration is the duration used when a collection has no
// duration configured.
//
// It is PocketBase's own default for the `users` collection, so an
// instance whose collection was never configured behaves the way the
// framework's would.
const defaultTokenDuration = 5 * 24 * time.Hour

// mfaRequired reports whether the collection's MFA rule matches the
// account.
//
// The rule is the collection's `MFA.Rule` — a filter expression, evaluated
// the way the framework evaluates it (the framework's own `wantsMFA`).
// An empty rule means "everybody in this collection needs a second
// factor", which is the framework's default when MFA is enabled.
func mfaRequired(req Request) bool {
	// The collection is read as it is NOW, for the same reason the auth
	// rule is: a record carries the collection it was loaded with, and an
	// operator who just turned MFA on in the admin UI has changed the
	// collection in the database.
	collection, err := req.App.FindCollectionByNameOrId(req.Record.Collection().Name)
	if err != nil {
		// An unreadable collection is the SAFER answer: the framework
		// returns "true" on a rule failure for the same reason.
		return true
	}

	if !collection.MFA.Enabled {
		return false
	}

	// The method is part of the question: the framework's MFA rule can
	// require a second factor for one method only. A sign-in with no
	// method named is not an MFA flow.
	if req.Method == "" {
		return false
	}

	rule := collection.MFA.Rule
	if rule == "" {
		return true
	}

	// The rule is evaluated as a query over the account's own row, with
	// the account as the request's auth — the same shape the framework
	// uses.
	query := req.App.RecordQuery(collection).
		Select("(1)").
		AndWhere(dbx.HashExp{collection.Name + ".id": req.Record.Id})

	resolver := core.NewRecordFieldResolver(req.App, collection, &core.RequestInfo{
		Query:   map[string]string{},
		Headers: map[string]string{},
		Body:    map[string]any{},
		Auth:    req.Record,
	}, true)

	expr, err := search.FilterData(rule).BuildExpr(resolver)
	if err != nil {
		// A broken rule is the SAFER answer: the framework returns
		// "true" on a rule failure for the same reason.
		return true
	}

	if err := resolver.UpdateQuery(query); err != nil {
		return true
	}

	var exists int
	if err := query.AndWhere(expr).Limit(1).Row(&exists); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return true
	}

	return exists > 0
}

// recordOrigin records the login's origin and sends the login alert.
//
// It is PocketBase's own `authAlert`, reproduced because the framework's
// copy is unexported: the origin row records the IP and user agent the
// account signed in from, and the alert is the mail that tells the account
// about a NEW origin.
//
// The first login is not alerted — the framework skips it too, because a
// brand-new account has no origin to be surprised by.
func recordOrigin(req Request) error {
	if req.HTTP == nil {
		// A token refresh has no new origin.
		return nil
	}

	collection := req.Record.Collection()
	if !collection.AuthAlert.Enabled {
		return nil
	}

	ip := req.clientIP()
	userAgent := req.HTTP.UserAgent()
	if len(userAgent) > 200 {
		userAgent = userAgent[:200] + "..."
	}

	fingerprint := security.MD5(ip + userAgent)
	alertInfo := types.NowDateTime().String() + " - " + ip + " " + userAgent

	origins, err := req.App.FindAllAuthOriginsByRecord(req.Record)
	if err != nil {
		return err
	}

	isFirstLogin := len(origins) == 0

	var currentOrigin *core.AuthOrigin
	for _, origin := range origins {
		if origin.Fingerprint() == fingerprint {
			currentOrigin = origin
			break
		}
	}
	if currentOrigin == nil {
		currentOrigin = core.NewAuthOrigin(req.App)
		currentOrigin.SetCollectionRef(collection.Id)
		currentOrigin.SetRecordRef(req.Record.Id)
		currentOrigin.SetFingerprint(fingerprint)
	}

	// The alert goes out only for a NEW origin on an account that has
	// signed in before.
	if !isFirstLogin && currentOrigin.IsNew() && req.Record.Email() != "" {
		if err := mails.SendRecordAuthAlert(req.App, req.Record, alertInfo); err != nil {
			return err
		}
	}

	return req.App.Save(currentOrigin)
}

// clientIP returns the address the sign-in came from.
func (r Request) clientIP() string {
	if r.RealIP != "" {
		return r.RealIP
	}
	if r.HTTP != nil {
		if host, _, err := net.SplitHostPort(r.HTTP.RemoteAddr); err == nil {
			return host
		}
		return r.HTTP.RemoteAddr
	}
	return ""
}

// ipInList reports whether the address is in the list of allowed IPs or
// subnets.
//
// It is PocketBase's own `apis.isIPInList`, reproduced because the
// framework's copy is unexported: an entry may be a plain address
// ("192.168.1.1") or a CIDR subnet ("192.168.1.0/24").
func ipInList(ipsOrSubnets []string, ip string) bool {
	if ip == "" {
		return false
	}

	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}

	for _, entry := range ipsOrSubnets {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}

		if strings.Contains(entry, "/") {
			_, subnet, err := net.ParseCIDR(entry)
			if err != nil {
				continue
			}
			if subnet.Contains(parsed) {
				return true
			}
			continue
		}

		allowed := net.ParseIP(entry)
		if allowed == nil {
			continue
		}
		if allowed.Equal(parsed) {
			return true
		}
	}

	return false
}
