// Package ui serves the Miniflux reader's web interface under the module's
// mount prefix (`/flux`).
//
// # What is ported, and what is not
//
// The READING experience is here: the unread list, the history, the starred
// list, search, the entry page, and the login/logout pair that PocketBase backs.
// The templates are upstream's own, unmodified, so the UI looks and behaves as
// Miniflux's does.
//
// The ADMINISTRATIVE screens are NOT ported, because the things they manage no
// longer exist here: user CRUD, API keys, sessions, WebAuthn and the 30+
// integrations are all PocketBase's or are deferred. Porting a screen that edits
// a table the port does not have would be a page that cannot save.
//
// # The prefix problem
//
// Upstream supports a `BASE_URL` prefix and builds every URL through its
// `routePath` template function, so the templates need no editing for `/flux`:
// the function receives the prefix once, at engine construction. What must be
// right is that EVERY route the templates and the bundled JavaScript ask for is
// actually mounted here — a path under `/flux` that is not registered falls
// through to the SPA catch-all and answers 200 with markup, which the browser
// then parses as whatever it expected.
package ui

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/locale"
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/handler"
	"github.com/incurl/riff/pb/miniflux/template"
	"github.com/incurl/riff/pb/miniflux/ui/static"
)

// Options configures the UI.
type Options struct {
	// BasePath is the mount prefix (`/flux`).
	BasePath string
	// RootURL is the instance's origin, for the places a page needs an absolute
	// URL (a feed's own site link in a shared entry).
	RootURL string
	// Version is reported on the About page.
	Version string
	// APIEnabled publishes the REST API's existence.
	APIEnabled bool
	// The media proxy's settings.
	MediaProxyMode          string
	MediaProxyResourceTypes []string
	// Refresher enqueues a feed poll for the refresh buttons. A nil value
	// makes those buttons no-ops, which is what a bare test app has.
	Refresher Refresher

	// HandlerOptions is the reader configuration the out-of-refresh fetches
	// use — the scraper needs the same SSRF policy and HTTP identity as a poll.
	HandlerOptions handler.Options

	// FeedCreator creates a subscription. A nil value makes the add-a-feed form
	// answer with a message instead of pretending: the real one fetches and
	// parses the URL, which a bare test app has no fetcher for.
	FeedCreator FeedCreator

	// The reference User-Agent that a new subscription's form shows as a
	// placeholder. It is optional per feed, so the form only needs the default.
	DefaultUserAgent string
}

// Server is the reader's web interface.
type Server struct {
	app   core.App
	store Store
	tpl   *template.Engine
	opts  Options
}

// NewServer builds the UI.
//
// The template engine is parsed ONCE here rather than per request: parsing the
// 37-template set on every page render would be the single most expensive thing
// a page did.
func NewServer(app core.App, store Store, opts Options) (*Server, error) {
	// The asset bundles are GENERATED, not embedded ready-made: upstream
	// minifies the CSS, the JavaScript and the SVG icons at startup and computes
	// each bundle's checksum, which is what the URLs carry. Skipping this leaves
	// every bundle map empty — so every asset URL is a 404 and every page
	// references nothing, with no error anywhere to say why.
	if err := static.GenerateBinaryBundles(); err != nil {
		return nil, errors.Wrap(err, "miniflux: could not build the binary asset bundles")
	}
	if err := static.GenerateStylesheetsBundles(); err != nil {
		return nil, errors.Wrap(err, "miniflux: could not build the stylesheet bundles")
	}
	// WebAuthn is not ported, so the handler bundle omits its script. The flag
	// is passed rather than hardcoded so the two cannot drift.
	if err := static.GenerateJavascriptBundles(false); err != nil {
		return nil, errors.Wrap(err, "miniflux: could not build the script bundles")
	}

	engine := template.NewEngine(template.Options{
		BasePath:                opts.BasePath,
		RootURL:                 opts.RootURL,
		APIEnabled:              opts.APIEnabled,
		MediaProxyMode:          opts.MediaProxyMode,
		MediaProxyResourceTypes: opts.MediaProxyResourceTypes,
	})
	engine.ParseTemplates()

	return &Server{app: app, store: store, tpl: engine, opts: opts}, nil
}

// view accumulates the template arguments for one page.
type view struct {
	server *Server
	e      *core.RequestEvent
	params map[string]any
}

// newView starts a page and injects the arguments EVERY page needs.
//
// The layout reads the reader's theme, its custom CSS and the asset checksums,
// so they are set here rather than in each handler — a handler that forgot one
// would render a page with no stylesheet.
func (s *Server) newView(e *core.RequestEvent, user *model.User) *view {
	v := &view{server: s, e: e, params: map[string]any{}}

	theme := "system_sans_serif"
	if user != nil && user.Theme != "" {
		theme = user.Theme
	}
	v.Set("theme", theme)
	v.Set("cspNonce", newNonce())

	// The layout builds the stylesheet and script URLs from these checksums, so
	// they are the cache-busting half of the asset pipeline: a rebuilt bundle has
	// a new checksum and therefore a new URL.
	if bundle, ok := static.StylesheetBundles[theme+".css"]; ok {
		v.Set("theme_checksum", bundle.Checksum)
	}
	if bundle, ok := static.JavascriptBundles["app.js"]; ok {
		v.Set("app_js_checksum", bundle.Checksum)
	}
	if bundle, ok := static.JavascriptBundles["service-worker.js"]; ok {
		v.Set("sw_js_checksum", bundle.Checksum)
	}

	// The template engine type-asserts `language` to a string on every render
	// (engine.go's `Render`), so a page that did not set it PANICS rather than
	// rendering in the default language. It is set here, once, for every page.
	language := "en_US"
	if user != nil && user.Language != "" {
		language = user.Language
	}
	v.Set("language", language)

	// The layout dereferences `.user.*` unconditionally (its stylesheet, its
	// custom JS, its keyboard preference), and in Go templates a field on a nil
	// pointer is an ERROR — so a signed-out page would fail to render rather than
	// render anonymously. Upstream passes a zero-valued user for the same reason;
	// this does too, and the page then shows the anonymous defaults.
	if user == nil {
		user = &model.User{}
	}
	v.Set("user", user)

	// THE LAYOUT COMPARES SEVERAL VALUES UNCONDITIONALLY, AND A GO TEMPLATE
	// CANNOT COMPARE AN UNSET ONE: `gt <nil> 0` and `eq <nil> "unread"` are both
	// ERRORS, and an execution error takes the WHOLE PAGE down — every page, for
	// a value no page author thought about. They are seeded here, once, and the
	// handlers that know the real numbers overwrite them.
	v.Set("countUnread", 0)
	v.Set("countErrorFeeds", 0)
	// The settings menu's and the login page's switches, set explicitly rather than
	// left to a template's treatment of an absent key.
	//
	// apiEnabled is TRUE because the REST API is served; it is what shows the
	// API-keys link. disableLocalAuth stays FALSE because the login FORM is behind
	// `{{ if not disableLocalAuth }}` — setting it true to hide a menu entry would
	// hide the reader's way in.
	v.Set("apiEnabled", true)
	v.Set("disableLocalAuth", false)
	v.Set("webAuthnEnabled", false)
	// hasSaveEntry gates the entry lists' Save button. It is FALSE because that
	// button exists to fire the integrations hand-off (Pinboard, Instapaper, Nunux,
	// Espial) and set a `saved` flag, none of which this port has — so the button
	// would show a "saved" toast and do nothing. Set explicitly rather than left
	// unset: an absent key is only falsy by accident, and the next handler that
	// sets it would expose a control that cannot work.
	v.Set("hasSaveEntry", false)
	v.Set("menu", "")
	// `{{ if .flashErrorMessage }}` tolerates nil, but an explicit empty string
	// keeps the rendered markup identical whether or not a handler set it.
	v.Set("flashErrorMessage", "")
	v.Set("flashSuccessMessage", "")
	// The layout's logout form posts a CSRF token on EVERY page, and so does
	// every create/edit form, so the token is minted here rather than per page.
	//
	// THE COOKIE IS SET HERE TOO, and that is the half that makes it work: the
	// double submit compares the submitted field against a COOKIE, so a page that
	// rendered a token without handing the browser one could never pass its own
	// check — every form POST answered "invalid CSRF token". Only the login page
	// used to set the cookie, which is why only login ever worked.
	if csrf, err := newCSRFToken(); err == nil {
		v.Set("csrf", csrf)
		s.setCSRFCookie(e, csrf)
	}

	return v
}

// Set adds a template argument.
func (v *view) Set(name string, value any) *view {
	v.params[name] = value
	return v
}

// render writes the page.
//
// A template that cannot render is a 500 with the error in the log rather than a
// half-written page: a partial response would be cached by the browser and look
// like a layout bug on every later visit.
func (v *view) render(name string) error {
	body := v.server.tpl.Render(name+".html", v.params)

	v.e.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
	v.e.Response.Header().Set("Content-Security-Policy", v.csp())

	_, err := v.e.Response.Write(body)
	return err
}

// csp builds the page's Content-Security-Policy.
//
// The nonce is per REQUEST and is emitted on the layout's own <script> and
// <style> tags, so the policy allows the page's inline bootstrap without
// allowing any other inline script. `img-src *` is upstream's choice and it is
// the point of a feed reader: the images come from the publishers.
func (v *view) csp() string {
	// Checked assertions, not bare ones: csp() runs on every page, and a panic
	// here would be a 500 on a page whose content was fine. A missing user means
	// "no external fonts, no custom stylesheet", and a missing nonce means the
	// policy blocks the inline bootstrap — a broken page rather than an
	// insecure one.
	user, userOK := v.params["user"].(*model.User)
	if !userOK {
		user = nil
	}
	nonce, nonceOK := v.params["cspNonce"].(string)
	if !nonceOK {
		nonce = ""
	}

	fontSrc := ""
	styleSrc := "'nonce-" + nonce + "'"
	if user != nil && user.ExternalFontHosts != "" {
		fontSrc = user.ExternalFontHosts
		if user.Stylesheet != "" {
			styleSrc += " " + user.ExternalFontHosts
		}
	}

	directives := []struct{ name, value string }{
		{"default-src", "'none'"},
		{"connect-src", "'self'"},
		{"font-src", fontSrc},
		{"frame-src", "*"},
		{"img-src", "* data:"},
		{"manifest-src", "'self'"},
		{"media-src", "*"},
		{"require-trusted-types-for", "'script'"},
		{"script-src", "'nonce-" + nonce + "' 'strict-dynamic'"},
		{"style-src", styleSrc},
		{"trusted-types", "html url"},
	}

	policy := make([]string, 0, len(directives))
	for _, directive := range directives {
		if directive.value != "" {
			policy = append(policy, directive.name+" "+directive.value)
		}
	}
	return strings.Join(policy, "; ")
}

// routePath prefixes a path with the mount prefix.
func (s *Server) routePath(path string) string {
	return s.opts.BasePath + path
}

// newNonce returns a fresh per-request CSP nonce.
//
// A nonce that could be predicted would let an injected script carry the right
// value, which is the whole thing the policy exists to prevent.
func newNonce() string {
	buffer := make([]byte, 16)
	if _, err := rand.Read(buffer); err != nil {
		// A CSP nonce that could not be generated must not be a guessable
		// constant, so the page is served with an empty one — the policy then
		// blocks the inline bootstrap, which is a broken page rather than an
		// insecure one.
		return ""
	}
	return hex.EncodeToString(buffer)
}

// localeAvailable returns the translation catalogues this port ships.
//
// It is the locale package's own list, so the settings page offers a language
// exactly when a catalogue exists for it: a selector offering a language with no
// catalogue would render every label as its raw key.
func localeAvailable() map[string]string {
	return locale.AvailableLanguages
}

// Refresher enqueues a feed poll.
//
// An empty feedID means every feed of the user.
type Refresher interface {
	RefreshFeed(userID, feedID string) error
}

// FeedCreator creates a subscription from a submitted form.
//
// It returns an ERROR rather than a feed: the form's only use for the result is
// the message when it fails, and the page redirects on success.
type FeedCreator interface {
	CreateFeed(userID string, request *model.FeedCreationRequest) error
}
