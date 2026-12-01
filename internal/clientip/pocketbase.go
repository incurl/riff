package clientip

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/pocketbase/pocketbase/core"
)

// resolver is the client-address resolver this instance uses.
//
// It is configured ONCE, at boot, from the operator's trusted-proxy
// configuration, and every surface that needs the client's address reads
// it from here. There is one resolver and one answer, so two surfaces
// cannot report two different clients for the same request.
var (
	resolverMu sync.RWMutex
	resolver   *Resolver
)

// Configure installs the resolver for this process.
//
// It is called once, from the entrypoint, with the operator's trusted-proxy
// configuration. An empty configuration means the default ("private"),
// which is the common self-host layout.
//
// A configuration that does not parse is a FATAL error rather than a
// silent fallback: an operator who listed their real proxy and mistyped
// it would otherwise get the default, and the default trusts every peer on
// the private network — the opposite of what they asked for.
func Configure(trustedProxies []string) error {
	parsed, err := ParseTrustedProxies(trustedProxies)
	if err != nil {
		return err
	}

	resolverMu.Lock()
	resolver = parsed
	resolverMu.Unlock()

	return nil
}

// Installed returns the installed resolver.
//
// It never returns nil: before `Configure` runs, the resolver is the
// default one, so a request that arrives before the configuration is
// applied is resolved by the same rules as every other request rather
// than by no rules at all.
func Installed() *Resolver {
	resolverMu.RLock()
	defer resolverMu.RUnlock()

	if resolver == nil {
		return MustParseTrustedProxies(nil)
	}
	return resolver
}

// ClientIP returns the client address of the request.
//
// It is the ONE way a riff surface asks "who is this?", and it answers
// with the resolver's rules: the peer address, unless the peer is a
// trusted proxy, in which case the forwarding headers are read.
//
// A request that has no address at all (a test's bare event, a UNIX
// socket) answers with an empty string rather than a guess, because a
// guess is a bucket every such caller shares.
func ClientIP(e *core.RequestEvent) string {
	if e == nil || e.Request == nil {
		return ""
	}
	return Installed().Resolve(e.Request.RemoteAddr, e.Request.Header)
}

// ClientIPFromHTTP returns the client address of a plain HTTP request.
//
// It is the same resolver, for the surfaces that hold an `*http.Request`
// rather than a PocketBase event.
func ClientIPFromHTTP(request *http.Request) string {
	if request == nil {
		return ""
	}
	return Installed().Resolve(request.RemoteAddr, request.Header)
}

// ApplyTrustedProxy writes the instance's trusted-proxy configuration into
// PocketBase's own settings.
//
// The framework resolves the client address in `RealIP()` from
// `Settings.TrustedProxy.Headers`, and that answer reaches the framework's
// rate limiter, the activity log and the superuser IP allow-list. Leaving
// it unset means every caller behind a reverse proxy resolves to the
// proxy's address — so the framework's limiter becomes one shared bucket
// for the whole internet, which is why `RIFF_RATE_LIMIT` was documented as
// unsafe behind caddy.
//
// The headers written are the ones the resolver reads, so the framework
// and riff resolve the same chain. The framework takes the RIGHTMOST
// parseable entry of the header, which is the entry the resolver takes
// when there is exactly one proxy in the chain — the common layout.
//
// It only fills an EMPTY configuration: a live one is authoritative,
// because the values are visible in PocketBase's own dashboard and may
// have been changed there.
func ApplyTrustedProxy(app core.App, trustedProxies []string) error {
	if app == nil {
		return nil
	}

	settings := app.Settings()
	if len(settings.TrustedProxy.Headers) > 0 {
		// A live configuration is authoritative — it is visible in the
		// dashboard and may have been changed there.
		return nil
	}

	headers := TrustedProxyHeaders(trustedProxies)
	if len(headers) == 0 {
		return nil
	}

	updated, err := settings.Clone()
	if err != nil {
		return err
	}
	updated.TrustedProxy.Headers = headers

	if err := app.Save(updated); err != nil {
		return err
	}

	slog.Info("proxy: the trusted-proxy headers were applied to PocketBase's settings",
		slog.Any("headers", headers))

	return nil
}

// TrustedProxyHeaders returns the forwarding headers the framework should
// read for the given trusted-proxy configuration.
//
// The headers are the ones the resolver reads. The trusted-proxy SET is
// what decides whether they are read AT ALL, and that decision is the
// resolver's — so the framework's answer is advisory where the resolver's
// is authoritative.
//
// A configuration of "none" trusts no proxy, so the framework must read
// no header either: a header read unconditionally is a header a client can
// forge.
func TrustedProxyHeaders(trustedProxies []string) []string {
	entries := []string{}
	for _, value := range trustedProxies {
		for entry := range strings.SplitSeq(value, ",") {
			if entry = strings.TrimSpace(entry); entry != "" {
				entries = append(entries, strings.ToLower(entry))
			}
		}
	}

	for _, entry := range entries {
		if entry == KeywordNone {
			return nil
		}
	}

	return []string{"X-Forwarded-For", "X-Real-Ip"}
}
