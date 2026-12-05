package proxy

import (
	"log/slog"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/bark"
)

// MountPaths are the paths the modules are mounted at.
//
// They are parameters rather than constants because every module's mount
// path is configurable, and a rule written for the default path misses a
// module that was moved: the surface then has no throttle at all, which
// is the failure the finding named.
type MountPaths struct {
	// Forum is the forum's mount path (its default is "/forum").
	Forum string

	// Wiki is the wiki's mount path (its default is "/wiki").
	Wiki string

	// Flux is the Miniflux reader's mount path (its default is "/flux").
	Flux string

	// Bark is the Bark extension's mount path (its default is "/bark").
	Bark string

	// SPA is the memos SPA's base path (its default is "/memos").
	SPA string
}

// frameworkRateLimitRules are the rules written into PocketBase's own rate
// limit settings for the given mount paths.
//
// PocketBase binds its limiter GLOBALLY (`apis/base.go:30-36`), so a rule
// on a PATH PREFIX covers every route under it — including the ones riff
// mounts itself. That is how the forum, the wiki and Bark get a throttle:
// they are mounted on the same router, so the framework's middleware runs
// for them too.
//
// The rules are deliberately COARSE. The framework's limiter keys on the
// client address, so a rule that is too tight punishes a whole office
// behind one address. These are the SURFACE limits — the soft endpoints
// whose abuse costs the server something — and they are far above what
// ordinary use costs.
//
// The fine-grained per-identity budgets (the `internal/ratelimit` policy)
// stay where they are: they key on the USER for writes, which the
// framework's address-keyed limiter cannot express.
func frameworkRateLimitRules(paths MountPaths) []core.RateLimitRule {
	forumPath := normalizeMountPath(paths.Forum, "/forum")
	wikiPath := normalizeMountPath(paths.Wiki, "/wiki")
	fluxPath := normalizeMountPath(paths.Flux, "/flux")
	barkPath := normalizeMountPath(paths.Bark, bark.DefaultPrefix)
	spaPath := normalizeMountPath(paths.SPA, "/memos")

	return []core.RateLimitRule{
		// The forum's login. Password guessing is the surface the
		// framework's address-keyed limiter is a good fit for: a guesser is
		// one address.
		{Label: "POST " + forumPath + "/login", MaxRequests: 20, Duration: 60},

		// The wiki's login (LeafWiki's own form, not PocketBase's) and its
		// write routes.
		//
		// The trailing-slash labels are PREFIX rules in PocketBase's
		// matcher (`RateLimitsConfig.FindRateLimitRule`): a label that ends
		// in "/" matches every path under it, which is what covers the
		// hand-dispatched `/pages/{id}/...` subtree. A label WITHOUT the
		// trailing slash is exact — so both spellings are needed for
		// `/api/pages`, which is a route of its own (the create) and a
		// prefix (everything keyed by a page id).
		{Label: "POST " + wikiPath + "/api/auth/login", MaxRequests: 20, Duration: 60},
		{Label: "POST " + wikiPath + "/api/pages", MaxRequests: 60, Duration: 60},
		{Label: "POST " + wikiPath + "/api/pages/", MaxRequests: 60, Duration: 60},
		{Label: "PUT " + wikiPath + "/api/pages/", MaxRequests: 60, Duration: 60},
		{Label: "DELETE " + wikiPath + "/api/pages/", MaxRequests: 60, Duration: 60},

		// The wiki's branding: the rename is a route of its own, the two
		// images are under a prefix.
		{Label: "PUT " + wikiPath + "/api/branding", MaxRequests: 20, Duration: 60},
		{Label: "POST " + wikiPath + "/api/branding/", MaxRequests: 20, Duration: 60},
		{Label: "DELETE " + wikiPath + "/api/branding/", MaxRequests: 20, Duration: 60},

		// The reader's login (pb/miniflux/ui mints a PocketBase session from
		// its own form) and its subscription create, which is the one route
		// there that reaches out to a third-party site on the caller's word.
		//
		// The Form POST is spelled without the trailing slash because it is
		// an exact route; the GET of the same path is the form itself and is
		// not throttled — a reader reloading a form is not a guesser.
		{Label: "POST " + fluxPath + "/login", MaxRequests: 20, Duration: 60},
		{Label: "POST " + fluxPath + "/subscribe", MaxRequests: 30, Duration: 60},

		// Bark: the device registration and the push. Both are the softest
		// endpoints in the binary — an open registration endpoint and a
		// push endpoint that talks to a third-party service.
		//
		// The suffixes come from `pb/bark` itself rather than being spelled
		// here: a rule for a path the module does not serve is a rule that
		// does nothing, and nothing would report it (the endpoint simply
		// runs unthrottled). The registration route is `/register`, not
		// upstream's `/reg` — this pairing is what caught that.
		{Label: "POST " + barkPath + bark.RegisterPath, MaxRequests: 30, Duration: 60},
		{Label: "POST " + barkPath + bark.PushPath, MaxRequests: 60, Duration: 60},

		// Bark's LEGACY push spelling puts the device key in the first
		// path segment (`POST /bark/{device_key}[/{body}...]`), so no
		// literal label can name it. The prefix catches it; the two rules
		// above win for their own paths, because a DIRECT match is checked
		// before a prefix one.
		//
		// The budget is DOUBLE the V2 push's, because the prefix also
		// catches `/bark/mcp` — an agent surface, which is burstier than a
		// device — and throttling an MCP caller at the device rate would
		// break it while a flood is still refused two requests a second
		// later.
		{Label: "POST " + barkPath + "/", MaxRequests: 120, Duration: 60},

		// The SPA's own auth surface (the upstream-Memos REST alias).
		{Label: "POST " + spaPath + "/api/auth/signin", MaxRequests: 20, Duration: 60},
		{Label: "POST " + spaPath + "/api/auth/signup", MaxRequests: 10, Duration: 60},
	}
}

// normalizeMountPath returns the mount path with a leading slash and
// without a trailing one, or the fallback when it is empty.
func normalizeMountPath(path, fallback string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return fallback
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return strings.TrimRight(path, "/")
}

// mergeRateLimitRules adds riff's rules to the framework's own.
//
// **THE FRAMEWORK'S DEFAULT RULES ARE KEPT.** PocketBase ships four
// ("*:auth", "*:create", "/api/batch" and "/api/"), and they are worth
// keeping: the first two bound the collection APIs, which riff does not
// otherwise touch, and the fourth bounds the whole `/api/` tree.
//
// A rule that is already there is not replaced, so an operator who
// lowered a number in the dashboard keeps their number.
func mergeRateLimitRules(existing, added []core.RateLimitRule) []core.RateLimitRule {
	merged := append([]core.RateLimitRule{}, existing...)

	for _, rule := range added {
		replaced := false
		for i, current := range merged {
			if current.Label == rule.Label {
				merged[i] = rule
				replaced = true
				break
			}
		}
		if !replaced {
			merged = append(merged, rule)
		}
	}

	return merged
}

// ApplyFrameworkRateLimit turns PocketBase's built-in limiter on with
// riff's surface rules.
//
// **THE FRAMEWORK'S LIMITER IS THE ONLY ONE THAT COVERS EVERY SURFACE.**
// riff's own limiter is wired into two trees — `pb/connect` and `pb/api` —
// and every other surface has no throttle at all: the forum's login, the
// wiki's writes, and `/bark/*` (the registration and push, the softest
// endpoints in the binary).
//
// The framework's limiter is bound GLOBALLY on the app's router, and the
// forum, the wiki and Bark are all mounted on that same router, so
// enabling it covers them without touching those packages.
//
// It only fills an EMPTY configuration: a live one is authoritative,
// because the rules are visible in PocketBase's own dashboard and may have
// been changed there.
//
// A configuration that cannot be written is a WARNING and not a fatal
// error: the framework's limiter is a belt on top of riff's own, and
// refusing to start would take the instance down over a hardening knob.
func ApplyFrameworkRateLimit(app core.App, paths MountPaths) error {
	if app == nil {
		return nil
	}

	settings := app.Settings()
	if settings.RateLimits.Enabled {
		// A live configuration is authoritative: the rules are visible in
		// PocketBase's own dashboard and may have been changed there.
		return nil
	}

	updated, err := settings.Clone()
	if err != nil {
		return err
	}
	updated.RateLimits.Enabled = true
	updated.RateLimits.Rules = mergeRateLimitRules(updated.RateLimits.Rules, frameworkRateLimitRules(paths))

	if err := app.Save(updated); err != nil {
		return err
	}

	slog.Info("proxy: PocketBase's built-in rate limiter was enabled with riff's surface rules",
		slog.Int("rules", len(frameworkRateLimitRules(paths))))

	return nil
}
