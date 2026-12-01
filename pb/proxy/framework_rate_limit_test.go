package proxy

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
	"github.com/incurl/riff/pb/bark"

	_ "github.com/incurl/riff/pb/migrations"
)

// newTestApp boots a PocketBase app.
func newTestApp(t *testing.T) core.App {
	t.Helper()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "pb_proxy_test",
	})
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	require.NoError(t, app.Bootstrap())
	testutil.DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations())

	return app
}

// The framework's built-in limiter.
//
// riff's own limiter is wired into two trees — `pb/connect` and `pb/api` —
// and every other surface has no throttle at all: the forum's login, the
// wiki's write routes, and `/bark/*` (the registration and push, the
// softest endpoints in the binary).
//
// PocketBase binds its limiter GLOBALLY on the app's router, and the
// forum, the wiki and Bark are all mounted on that same router — so
// enabling it covers them without touching those packages.

// TestApplyFrameworkRateLimit_TheLimiterIsEnabled pins that the framework's
// limiter is turned on with riff's surface rules.
func TestApplyFrameworkRateLimit_TheLimiterIsEnabled(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{}))

	settings := app.Settings()
	assert.True(t, settings.RateLimits.Enabled, "the framework's limiter must be enabled")
	assert.NotEmpty(t, settings.RateLimits.Rules, "the limiter must have rules")
}

// TestApplyFrameworkRateLimit_TheFrameworksOwnRulesAreKept pins that the
// framework's default rules survive.
//
// PocketBase ships four ("*:auth", "*:create", "/api/batch" and "/api/"),
// and they are worth keeping: the first two bound the collection APIs,
// which riff does not otherwise touch, and the fourth bounds the whole
// `/api/` tree.
func TestApplyFrameworkRateLimit_TheFrameworksOwnRulesAreKept(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{}))

	labels := map[string]bool{}
	for _, rule := range app.Settings().RateLimits.Rules {
		labels[rule.Label] = true
	}

	for _, label := range []string{"*:auth", "*:create", "/api/batch", "/api/"} {
		assert.True(t, labels[label], "the framework's own rule %q must be kept", label)
	}
}

// TestApplyFrameworkRateLimit_TheForumTheWikiAndBarkAreCovered pins that
// the surfaces riff's own limiter does not reach are covered.
//
// These are the surfaces the finding named: the forum's login, the wiki's
// login and writes, and Bark's registration and push. A rule that is
// missing for one of them is a surface with no throttle at all.
func TestApplyFrameworkRateLimit_TheForumTheWikiAndBarkAreCovered(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{}))

	labels := map[string]bool{}
	for _, rule := range app.Settings().RateLimits.Rules {
		labels[rule.Label] = true
	}

	for _, label := range []string{
		"POST /forum/login",
		"POST /wiki/api/auth/login",
		"POST /bark" + bark.RegisterPath,
		"POST /bark" + bark.PushPath,
	} {
		assert.True(t, labels[label], "the surface %q must have a rate limit rule", label)
	}
}

// TestApplyFrameworkRateLimit_TheRulesMatchTheRealRequestPaths is the
// guard that a rule NAMES A PATH THE MODULES ACTUALLY SERVE.
//
// A rule for a path nobody serves is a rule that does nothing, and nothing
// reports it: the endpoint simply runs unthrottled while the settings page
// shows a throttle that looks configured. That is exactly how the first
// version of these rules shipped `POST /bark/reg` for a route Bark serves
// at `/bark/register`.
//
// The check goes through POCKETBASE'S OWN MATCHER rather than comparing
// label strings, because the matcher is what decides whether a request is
// throttled: a label ending in "/" is a PREFIX rule and one without is
// EXACT, and only the matcher knows which spelling covers a given request.
//
// Every path below is a real route from the module's own route table —
// pb/bark/routes.go, pb/leafwiki/doc.go, pb/flarum/routes.go and
// pb/api/upstream_memos_rest.go.
func TestApplyFrameworkRateLimit_TheRulesMatchTheRealRequestPaths(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{}))

	tests := []struct {
		name        string
		requestPath string
		wantMax     int
	}{
		{"the forum's login", "/forum/login", 20},

		{"the wiki's login", "/wiki/api/auth/login", 20},

		// `/api/pages` is a route of its own (the create) AND a prefix
		// (every route keyed by a page id). Both spellings are needed:
		// a prefix label cannot match the bare path, because the matcher
		// tests `HasPrefix(label+"/", rule.Label)`.
		{"the wiki's page create", "/wiki/api/pages", 60},
		{"the wiki's page update", "/wiki/api/pages/abc123", 60},
		{"the wiki's page move", "/wiki/api/pages/abc123/move", 60},
		{"the wiki's page permalink", "/wiki/api/pages/permalink/abc123", 60},

		// The branding split: the rename is exact, the images are a prefix.
		{"the wiki's branding rename", "/wiki/api/branding", 20},
		{"the wiki's logo upload", "/wiki/api/branding/logo", 20},

		// Bark's registration and V2 push are exact matches, and its LEGACY
		// V1 push puts the device key in the first segment, where only the
		// prefix can reach it.
		{"bark's registration", "/bark/register", 30},
		{"bark's V2 push", "/bark/push", 60},
		// The legacy V1 push is caught by the `POST /bark/` PREFIX, which
		// also covers Bark's own `/mcp` endpoint — hence the wider budget.
		{"bark's V1 push", "/bark/abc123", 120},
		{"bark's V1 push with a body", "/bark/abc123/hello/world", 120},
		{"bark's MCP endpoint", "/bark/mcp", 120},

		{"the SPA's sign-in", "/memos/api/auth/signin", 20},
		{"the SPA's sign-up", "/memos/api/auth/signup", 10},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// The framework builds these labels for every request; the
			// method-prefixed spelling is what a rule may match on.
			labels := []string{"POST " + test.requestPath, test.requestPath}

			rule, ok := app.Settings().RateLimits.FindRateLimitRule(labels)
			require.True(t, ok, "no rate-limit rule matches %q — that surface is unthrottled", test.requestPath)
			assert.Equal(t, test.wantMax, rule.MaxRequests,
				"%q resolves to %q, not the intended rule", test.requestPath, rule.Label)
		})
	}
}

// TestApplyFrameworkRateLimit_EveryRuleLabelIsValid pins that every label
// survives PocketBase's own validation.
//
// `Settings.Validate` rejects a label that does not match
// `rateLimitRuleLabelRegex`, so an unsaveable rule would make the whole
// settings save fail and leave the limiter off — a hardening knob that
// cannot be turned on.
func TestApplyFrameworkRateLimit_EveryRuleLabelIsValid(t *testing.T) {
	app := newTestApp(t)

	rules := frameworkRateLimitRules(MountPaths{})
	require.NotEmpty(t, rules)

	for _, rule := range rules {
		assert.NoError(t, rule.Validate(), "the label %q must be valid", rule.Label)
	}

	// And the whole configuration saves, which is the assertion that
	// matters: Validate is also applied by app.Save.
	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{}))
	assert.True(t, app.Settings().RateLimits.Enabled)
}

// TestApplyFrameworkRateLimit_ALiveConfigurationIsAuthoritative pins that
// a configuration set in the dashboard is not overwritten.
//
// The rules are visible in PocketBase's own dashboard and may have been
// changed there.
func TestApplyFrameworkRateLimit_ALiveConfigurationIsAuthoritative(t *testing.T) {
	app := newTestApp(t)

	settings, err := app.Settings().Clone()
	require.NoError(t, err)
	settings.RateLimits.Enabled = true
	settings.RateLimits.Rules = []core.RateLimitRule{
		{Label: "POST /forum/login", MaxRequests: 3, Duration: 60},
	}
	require.NoError(t, app.Save(settings))

	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{}))

	rules := app.Settings().RateLimits.Rules
	require.Len(t, rules, 1, "a live configuration must not be replaced")
	assert.Equal(t, 3, rules[0].MaxRequests,
		"a live configuration's numbers must not be overwritten")
}

// TestApplyFrameworkRateLimit_AMovedModuleIsStillCovered pins that a
// module mounted at a NON-DEFAULT path is still covered.
//
// Every module's mount path is configurable, and a rule written for the
// default path misses a module that was moved — leaving that surface with
// no throttle at all, which is the failure the finding named.
func TestApplyFrameworkRateLimit_AMovedModuleIsStillCovered(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, ApplyFrameworkRateLimit(app, MountPaths{
		Forum: "/community",
		Wiki:  "/handbook",
		Bark:  "/push",
	}))

	labels := map[string]bool{}
	for _, rule := range app.Settings().RateLimits.Rules {
		labels[rule.Label] = true
	}

	for _, label := range []string{
		"POST /community/login",
		"POST /handbook/api/auth/login",
		"POST /push" + bark.RegisterPath,
	} {
		assert.True(t, labels[label], "the moved surface %q must have a rate limit rule", label)
	}
}
