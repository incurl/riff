// Package proxy configures PocketBase's own hardening from riff's
// operator-facing configuration.
//
// # WHY THIS PACKAGE EXISTS
//
// PocketBase resolves the client address and enforces its rate limit in
// ITS OWN middlewares, and riff cannot inject a resolver there. Two
// consequences follow, and both are what the leverage audit's finding 2
// named:
//
//  1. **THE TRUSTED-PROXY SETTING IS NEVER CONFIGURED.** PocketBase reads
//     `Settings.TrustedProxy.Headers` in `RealIP()`, and with that setting
//     unset every caller behind a reverse proxy resolves to the proxy's
//     address — so the framework's limiter becomes one shared bucket for
//     the whole internet, and the activity log and the superuser IP
//     allow-list name the proxy instead of the client.
//
//  2. **THE BUILT-IN LIMITER IS NEVER ENABLED.** It ships disabled, and
//     riff's own limiter is wired into exactly two trees (`pb/connect` and
//     `pb/api`). Every other surface has no throttle at all: the forum's
//     login, the wiki's write routes, and `/bark/*` (the registration and
//     push, the softest endpoints in the binary).
//
// # WHAT IS HERE
//
// `ApplyFrameworkRateLimit` turns PocketBase's built-in limiter on with
// riff's surface rules. The limiter is bound GLOBALLY on the app's
// router, and the forum, the wiki and Bark are all mounted on that same
// router — so enabling it covers them without touching those packages.
//
// # THE RESOLVER IS ELSEWHERE
//
// The client address itself is resolved by `internal/clientip`, which is
// the ONE resolver and the only production caller of the trusted-proxy
// configuration. `internal/clientip.ApplyTrustedProxy` derives
// PocketBase's own trusted-proxy setting from the same configuration, so
// the framework and riff cannot disagree about which peer may set the
// forwarding headers.
//
// This package is here because the framework's rate-limit settings are
// riff's BUSINESS — the rules name riff's own surfaces — while the
// resolver is a leaf that any surface may ask.
package proxy
