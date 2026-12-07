// Package main is the riff binary entrypoint.
//
// riff is a PO-33 community site: a PocketBase-based backend serving
// memos, patches, samples, and spaces for PO-33 sampler creators.
package main

import (
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/plugins/migratecmd"

	"github.com/incurl/riff/internal/clientip"
	"github.com/incurl/riff/internal/guard"
	"github.com/incurl/riff/internal/profile"
	"github.com/incurl/riff/internal/ratelimit"
	"github.com/incurl/riff/internal/version"
	"github.com/incurl/riff/pb/api"
	"github.com/incurl/riff/pb/bark"
	"github.com/incurl/riff/pb/connect"
	"github.com/incurl/riff/pb/flarum"
	"github.com/incurl/riff/pb/hooks"
	"github.com/incurl/riff/pb/inkos"
	"github.com/incurl/riff/pb/jobs"
	"github.com/incurl/riff/pb/leafwiki"
	"github.com/incurl/riff/pb/miniflux"
	"github.com/incurl/riff/pb/proxy"

	// Register our Go migrations in core.AppMigrations. The blank import
	// is intentional: each migration file uses an init() function to call
	// migrations.Register(...), which is what makes them discoverable to
	// the migratecmd plugin and to RunAllMigrations() on Bootstrap.
	_ "github.com/incurl/riff/pb/migrations"

	"github.com/incurl/riff/server/frontend"
	"github.com/incurl/riff/server/mcp"
)

// mcpSpecPath returns the path to the OpenAPI document the MCP
// service reads at startup. The default is the file `buf generate`
// is expected to produce; MCP_OPENAPI_SPEC lets operators (and
// tests) point at an alternative location without rebuilding the
// binary. The path is resolved against the process working
// directory before returning so a relative override and a
// relative default behave the same.
func mcpSpecPath() string {
	raw := os.Getenv("MCP_OPENAPI_SPEC")
	if raw == "" {
		raw = filepath.Join("proto", "gen", "openapi.yaml")
	}
	return raw
}

// envBool reports whether name is set in the process environment
// to a truthy value (1, true, yes, on — case-insensitive). The
// default is false so the rest of the binary sees "feature off"
// unless an operator explicitly opts in. Used today for
// RIFF_RATE_LIMIT.
func envBool(name string) bool {
	v := os.Getenv(name)
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false
	}
	return b
}

// envOr returns the environment variable's value, or the fallback when
// the variable is unset or empty.
func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// envList returns the comma-separated values of the environment variable
// name, or nil when it is unset or empty.
//
// It is the reader for a list-shaped operator setting. A value with
// spaces around a comma is trimmed, so "a, b" and "a,b" are the same
// list.
func envList(name string) []string {
	value := os.Getenv(name)
	if value == "" {
		return nil
	}
	values := []string{}
	for _, entry := range strings.Split(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			values = append(values, entry)
		}
	}
	if len(values) == 0 {
		return nil
	}
	return values
}

// main is the entrypoint.
func main() {
	app := pocketbase.NewWithConfig(pocketbase.Config{
		DefaultDataDir: "./pb_data",
	})

	// --- CLI plugins -----------------------------------------------------
	// The migratecmd plugin wires our Go migrations into PocketBase's
	// `migrate` subcommand and `automigrate` flag, mirroring what the
	// jsvm-backed JS migrations do for the standalone binary.
	migratecmd.MustRegister(app, app.RootCmd, migratecmd.Config{
		Automigrate: true,
		Dir:         "pb/migrations",
	})

	// --- Profile --------------------------------------------------------
	// Build a default profile so the MCP origin allow-list has
	// something to compare against. RIFF_INSTANCE_URL populates
	// the canonical URL the email dispatcher and MCP origin
	// check share; an empty value is the safe default that
	// disables both the email side and the cross-origin
	// allow-list.
	prof := buildProfileFromEnv()

	// --- Rate limiter ---------------------------------------------------
	// The Connect registration loop consults this limiter per
	// procedure (see pb/connect/ratelimit.go for the procedure
	// table). A nil limiter keeps the previous unbounded behaviour,
	// which is the default; operators that flip
	// Profile.RateLimit (today's only knob is RIFF_RATE_LIMIT=1
	// wired up here) get the conservative in-memory policy from
	// ratelimit.DefaultPolicy() instead. A persistent or
	// distributed limiter can be slotted in here without
	// touching pb/connect/ — the ratelimit.Limiter interface is
	// the seam.
	var rateLimiter ratelimit.Limiter
	if prof.RateLimit {
		rateLimiter = ratelimit.NewMemoryLimiter(ratelimit.DefaultPolicy())
	}

	// --- The client address ---------------------------------------------
	// ONE resolver answers "who is this?" for every surface: the rate
	// limits, the session records, the activity log, the superuser IP
	// allow-list and the login's origin.
	//
	// The trusted-proxy configuration is the operator's
	// RIFF_TRUSTED_PROXIES (CIDRs, addresses, or the keywords "private"
	// and "none"); the default is "private", which covers the common
	// self-host layout — a reverse proxy on the same host or on the
	// container network — without trusting the public internet.
	//
	// A configuration that does not parse is FATAL: an operator who
	// listed their real proxy and mistyped it would otherwise get the
	// default, and the default trusts every peer on the private network.
	if err := clientip.Configure(prof.TrustedProxies); err != nil {
		log.Fatalf("RIFF_TRUSTED_PROXIES: %v", err)
	}

	// --- Resource bounds (ALWAYS ON) ------------------------------------
	// The two rate limiters above are OPT-IN and key on a client
	// address; neither bounds the two things that actually take a
	// small machine down, which is memory and concurrency. `guard` is
	// the always-on half: a body ceiling, a per-client and global
	// in-flight ceiling, the server's idle timeout, and a forensic
	// ledger that attributes load to a caller.
	//
	// It is deliberately NOT opt-in. The incident this was written for
	// happened on an instance where every optional hardening knob was
	// off, and a bound an operator has to remember to enable is a bound
	// that is off on the day it is needed. Every ceiling is far above
	// ordinary traffic and each can be raised through RIFF_GUARD_*.
	bounds := guard.Configure(guard.FromEnv())
	guard.SetTrustedProxies(prof.TrustedProxies)
	slog.Info("guard: resource bounds are active",
		slog.Int64("max_body_bytes", bounds.MaxBodyBytes),
		slog.Int64("max_upload_bytes", bounds.MaxBodyBytesUpload),
		slog.Int("max_inflight_per_client", bounds.MaxInFlightPerClient),
		slog.Int("max_inflight_total", bounds.MaxInFlightTotal),
		slog.Duration("read_header_timeout", bounds.ReadHeaderTimeout),
		slog.Duration("idle_timeout", bounds.IdleTimeout),
	)

	// --- The framework's own hardening ----------------------------------
	// Two PocketBase settings are derived from the operator's
	// configuration, because the framework resolves the client address and
	// enforces the rate limit in ITS OWN middlewares — and riff cannot
	// inject its resolver there.
	//
	// The trusted-proxy setting makes the framework read the same
	// forwarding headers the resolver reads. The built-in limiter covers
	// the surfaces riff's own limiter does not reach: the forum's login,
	// the wiki's writes and `/bark/*`.
	//
	// Both are applied on OnServe, because the app's settings are loaded
	// during the bootstrap and the OnServe hook runs after it.
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		defer func() { _ = e.Next() }()

		if err := clientip.ApplyTrustedProxy(e.App, prof.TrustedProxies); err != nil {
			slog.Warn("proxy: the trusted-proxy headers could not be applied",
				slog.String("error", err.Error()))
		}
		if prof.FrameworkRateLimit {
			// The rules are written for the paths the modules are
			// ACTUALLY mounted at: every module's mount path is
			// configurable, and a rule written for the default path
			// misses a module that was moved — leaving that surface with
			// no throttle at all.
			mountPaths := proxy.MountPaths{
				Forum: prof.ForumBasePath,
				Wiki:  leafwiki.DefaultPrefix,
				Flux:  miniflux.DefaultPrefix,
				Bark:  bark.DefaultPrefix,
				SPA:   "/memos",
			}
			if err := proxy.ApplyFrameworkRateLimit(e.App, mountPaths); err != nil {
				slog.Warn("proxy: PocketBase's built-in rate limiter could not be enabled",
					slog.String("error", err.Error()))
			}
		}

		return nil
	})

	// --- Business logic hooks -------------------------------------------
	// Register all event hooks (spaces cascade, memos author auto-
	// assign, hashtag parse, space-membership gates, realtime
	// broadcasts, etc.). See pb/hooks/hooks.go for the entry point
	// and the individual subpackages for behavior.
	hooks.Register(app)

	// --- Background queue -----------------------------------------------
	// Every asynchronous workload — notification email, user-webhook
	// delivery, link previews, motion-photo inspection — runs on one embedded
	// Backlite queue inside this process. The tasks live in PocketBase's own
	// SQLite database, the dispatcher is a goroutine started on OnServe, and
	// the dashboard is mounted at <forum base path>/queue.
	//
	// The workers are supplied by pb/hooks because it owns the data the tasks
	// act on; pb/jobs owns only the durability, the retries and the dashboard.
	// Installing it BEFORE the hooks register is not required (the enqueue is
	// resolved at hook-fire time), but installing it before the app serves is.
	// The InkOS module is BUILT here and mounted further down: its chapter worker has
	// to reach the queue installed below, and the queue has to exist before anything
	// can enqueue into it. Building is side-effect free — the routes and hooks mount
	// in RegisterModule — so the order costs nothing.
	inkosOptions := inkos.Options{
		Prefix:  envOr("RIFF_INKOS_BASE_PATH", inkos.DefaultPrefix),
		Version: version.Version,
	}
	inkosModule := inkos.NewModule(app, inkosOptions)

	workers := hooks.Workers(app)
	workers.InkOSChapter = inkosModule.ChapterWorker()
	workers.InkOSTranslation = inkosModule.TranslationWorker()
	workers.InkOSReconstruction = inkosModule.ReconstructionWorker()

	if _, err := jobs.Install(app, jobs.Options{
		BasePath: envOr("RIFF_FORUM_BASE_PATH", flarum.DefaultBasePath),
		Workers:  workers,
		Logger:   slog.Default(),
	}); err != nil {
		log.Fatal(err)
	}

	// --- Notification email dispatcher ---------------------------------
	// The Phase 5 inbox work introduced a notification email
	// dispatcher that turns new notification rows into SMTP
	// messages. It is feature-gated on RIFF_INSTANCE_URL because
	// the dispatcher's email bodies link to URLs under
	// prof.InstanceURL; without that, every email would have a
	// broken link and the dispatcher would no-op with a warn
	// log. Wire it after hooks.Register so the in-process
	// goroutine can find the email-setting row by collection
	// name.
	if prof.InstanceURL != "" {
		hooks.InstallEmailDispatcher(prof, app)
	}

	// --- Custom REST routes ---------------------------------------------
	// /api/po33/* endpoints (feed, space memos, invite, move).
	//
	// SetAdvertisedVersion applies RIFF_MEMOS_VERSION before any
	// route is mounted, so the very first /api/v1/status probe
	// an operator runs after restart already sees the new
	// string. The default is "0.21.0" so a missing env var is
	// a no-op rather than a silent regression.
	api.SetAdvertisedVersion(os.Getenv("RIFF_MEMOS_VERSION"))
	connect.SetAdvertisedVersion(os.Getenv("RIFF_MEMOS_VERSION"))

	// --- Attachment download logging -------------------------------------
	// RIFF_FILE_ACCESS_LOG=1 turns on the per-request log of the
	// attachment download surface (pb/api/file_access_log.go). Every
	// line goes to the stdlib slog logger, which writes to stderr ->
	// supervisord -> /dev/stdout, which is what `fly logs` collects.
	// PocketBase's own app.Logger() would NOT: it writes into the
	// logs.db table.
	//
	// RIFF_FILE_ACCESS_LOG_TOKEN gates the surface: when it is set, only
	// requests presenting the token (X-Riff-Log-Token header or the
	// log_token query parameter) are logged. That keeps a public
	// instance's log stream from filling with lines nobody asked for.
	api.SetFileAccessLog(
		envBool("RIFF_FILE_ACCESS_LOG"),
		os.Getenv("RIFF_FILE_ACCESS_LOG_TOKEN"),
	)

	api.Register(app, rateLimiter)

	// --- Bark push notifications ----------------------------------------
	// /bark/* endpoints: the Bark iOS push API, ported from
	// finb/bark-server with the bbolt store replaced by the
	// `bark_devices` collection (see pb/bark/README.md).
	//
	// The device registrations live in the instance database, so they
	// survive a restart. The APNs client is created lazily on the
	// first push, so a missing APNs key does not stop the server from
	// starting.
	//
	// RIFF_BARK_* env vars override the APNs identifiers; the defaults
	// are the official Bark app's, which is what the embedded signing
	// key in pb/bark/apns_certs.go is bound to.
	barkOptions := bark.Options{
		APNsTopic:  os.Getenv("RIFF_BARK_APNS_TOPIC"),
		APNsKeyID:  os.Getenv("RIFF_BARK_APNS_KEY_ID"),
		APNsTeamID: os.Getenv("RIFF_BARK_APNS_TEAM_ID"),
		Version:    version.GetCurrentVersion(),
		Commit:     version.Commit,
	}
	if err := bark.RegisterWithOptions(app, barkOptions); err != nil {
		log.Fatal(err)
	}

	// --- Connect/gRPC services ------------------------------------------
	// /memos.api.v1.*/* endpoints. The Memos React frontend
	// talks to these; this is what makes Phase 4 "drop the
	// existing frontend in unchanged" work.
	//
	// connect.Register bootstraps the install-wide
	// signed-URL signer (see
	// pb/connect/sketch_signer_bootstrap.go). The
	// same signer is shared with the REST handlers
	// in pb/api/po33_device_pull.go via
	// SetDevicePullSigner, so the device-pull
	// `/sketches/{memoId}/download` route verifies
	// against the same key the SPA-facing
	// SketchService.PushSketch RPC used to mint the
	// URL. The signer is a closure-driven pointer
	// so a slow OnServe bootstrap does not race a
	// fast first request: the OnServe hook runs
	// before the HTTP listener is bound.
	// RIFF_FTS routes memo content search through the SQLite FTS5
	// index instead of the LIKE scan. Set before Register so the memo
	// server picks the mode up at construction.
	connect.SetFTSSearch(prof.FTS)
	if err := connect.Register(app, rateLimiter); err != nil {
		log.Fatal(err)
	}

	// Share the connect-side signer with the
	// REST handlers in pb/api/po33_device_pull.go
	// so the device-pull /sketches/{memoId}/download
	// route verifies against the same key the
	// SPA-facing SketchService.PushSketch RPC
	// used to mint the URL. The OnServe hook
	// runs after the connect package's hook
	// (which is what mints the signer) so the
	// accessor returns a non-nil value.
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		api.SetDevicePullSigner(connect.InstallSignedURLSignerForREST())
		return e.Next()
	})

	// --- Wiki module -----------------------------------------------------
	// /wiki/* (LeafWiki port). The Markdown pages live in
	// <DataDir>/leafwiki; the search/tag/link indexes are the
	// leafwiki_pages / leafwiki_links PocketBase collections.
	// Reads are public; writes need a PocketBase account unless the
	// operator sets RIFF_WIKI_PUBLIC_WRITE=1. The routes are bound
	// from an OnServe hook inside Register, so the storage directory
	// and the migrated collections exist by the time they are used.
	wikiOptions := leafwiki.Options{
		Version:     version.Version,
		PublicWrite: envBool("RIFF_WIKI_PUBLIC_WRITE"),
	}
	if err := leafwiki.Register(app, wikiOptions); err != nil {
		log.Fatal(err)
	}

	// --- Miniflux module -------------------------------------------------
	// /flux/* (the Miniflux v2 port). Feeds, entries and preferences live
	// in the miniflux_* collections; the reader reuses the shared `users`
	// collection as its account source. EVERY POLL IS A BACKLITE TASK on
	// the queue installed above, and "which feeds are due" is a
	// PocketBase cron job — so the module has no poller, no worker pool
	// and no shutdown path of its own. The routes and the cron job are
	// bound from an OnServe hook inside Register.
	minifluxOptions := miniflux.Options{
		Prefix:  envOr("RIFF_MINIFLUX_BASE_PATH", miniflux.DefaultPrefix),
		Version: version.Version,
	}
	if err := miniflux.Register(app, minifluxOptions); err != nil {
		log.Fatal(err)
	}

	// --- InkOS module ---------------------------------------------------
	// /ink/* (the writing pipeline). A book's TRUTH is a folder of JSON files
	// under <DataDir>/storage/inkos/books/<book-id>/, laid out exactly as InkOS
	// lays it out so the author can git-init, diff and sync it. The inkos_*
	// collections hold only the registry, job records and the audit trail —
	// never story state. See pb/inkos/doc.go for the concept map.
	if err := inkos.RegisterModule(inkosModule); err != nil {
		log.Fatal(err)
	}

	// --- Forum module ---------------------------------------------------
	// /forum/* (the Flarum-compatible forum). The module reuses the
	// shared PocketBase `users` collection as its account source and
	// keeps every forum-owned collection under the `forum_` prefix, so
	// it never collides with the host's own collections.
	// Locale selects which translation catalogue the forum shell loads.
	// The core ships `en`; the bundled Chinese language pack provides
	// `zh-Hans`. An empty or unknown value falls back to `en`, so a typo
	// never leaves the forum rendering raw translation keys.
	forumBasePath := envOr("RIFF_FORUM_BASE_PATH", flarum.DefaultBasePath)
	forumOptions := flarum.Options{
		BasePath:         forumBasePath,
		CollectionPrefix: envOr("RIFF_FORUM_COLLECTION_PREFIX", "forum_"),
		Locale:           envOr("RIFF_FORUM_LOCALE", ""),
	}
	if err := flarum.Register(app, forumOptions); err != nil {
		log.Fatal(err)
	}

	// --- SPA static handler --------------------------------------------
	// Serve the Vite build of the Memos React app from the root of
	// the HTTP listener. The package embeds server/frontend/dist
	// at compile time (the `pnpm release` step must run before
	// `go build` for that to compile; CI does this in the
	// build-frontend job, see .github/workflows/release.yml).
	// PocketBase's more specific routes (/_/*, /api/*, /mcp) take
	// precedence over the package's {path...} catch-all, so this
	// only serves what the framework does not.
	frontend.Register(app)

	// --- MCP endpoint ---------------------------------------------------
	// /mcp (Streamable HTTP). The service builds its tool catalog
	// from the OpenAPI document the connect handlers advertise.
	// A missing spec surfaces as a fatal startup error that
	// tells the operator to run `buf generate` — see
	// server/mcp/service.go for the message. The profile is
	// forwarded so the origin allow-list can match the
	// canonical instance URL (server/mcp/origin.go).
	// The MCP catalog is the OpenAPI-derived toolset PLUS the tools the
	// hand-written modules declare for themselves. They have no proto
	// document to derive a catalog from, so each module declares its tools
	// next to the routes they call (`pb/<module>/mcptools.go`), and the MCP
	// service executes them through the same in-process adapter the
	// generated tools use — same caller, same credentials, same access
	// rules. The prefixes are the ones the modules were registered with
	// just above, so a tool can never point at a path that is not mounted.
	mcpOptions := []mcp.Option{
		mcp.WithTools(leafwiki.MCPTools("")...),
		mcp.WithTools(flarum.MCPTools(forumBasePath)...),
		mcp.WithTools(bark.MCPTools("")...),
		// The writing module serves its own REST dialect, so its tools are declared
		// too. The prefix is the one it was registered with above, so a tool cannot
		// name a path that is not mounted.
		mcp.WithTools(inkos.MCPTools(inkosOptions.Prefix)...),
		// The reader speaks Miniflux's own REST dialect, so its tools are declared
		// too. The prefix is the one the module was registered with above, so a
		// tool can never name a path that is not mounted.
		mcp.WithTools(miniflux.MCPTools(minifluxOptions.Prefix)...),
	}
	if err := mcp.Register(app, prof, mcpSpecPath(), mcpOptions...); err != nil {
		log.Fatal(err)
	}

	// --- Custom serve port ----------------------------------------------
	// PB_PORT overrides the default 8090 at the very start of the serve
	// event, before the listener is bound. When set, we bind on
	// 0.0.0.0:<PB_PORT> so the server is reachable from outside the
	// container (Fly.io, Docker, etc.). Empty / unset leaves the
	// built-in default (127.0.0.1:8090) intact.
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if port := os.Getenv("PB_PORT"); port != "" {
			e.Server.Addr = "0.0.0.0:" + port
		}

		// --- Server timeouts ---------------------------------------------
		// PocketBase sets ReadTimeout, ReadHeaderTimeout and
		// WriteTimeout, but NOT IdleTimeout: its zero value means a
		// keep-alive connection may sit idle forever, holding a
		// goroutine and its read buffers. On a machine with a 250/300
		// concurrency ceiling, idle connections are a slow leak that
		// eventually costs the whole budget. Only the idle timeout is
		// tightened here; the read timeouts PocketBase chose are
		// deliberately generous (they have to cover a large upload) and
		// the body ceiling in `guard` is what bounds an abusive body.
		e.Server.IdleTimeout = bounds.IdleTimeout

		// --- The always-on resource guard --------------------------------
		// Bound to the ROUTER, not to `e.Server.Handler`: PocketBase's
		// own serve trigger assigns `e.Server.Handler` AFTER the OnServe
		// chain returns (apis/serve.go), so a wrap installed from a
		// handler is silently overwritten and never runs. The router
		// binding is the seam that survives, and it covers every surface
		// mounted on the router — including the routes the modules
		// register by hand, which is exactly what a per-route opt-in
		// would miss.
		e.Router.Bind(proxy.ResourceGuard())
		proxy.InstallResourceGuard(e.App, 5*time.Minute)

		return e.Next()
	})

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}

// buildProfileFromEnv reads the operator-facing env vars and
// returns a Profile with the corresponding fields populated.
//
// RIFF_INSTANCE_URL is the canonical external URL of the
// instance. Both the MCP origin allow-list and the notification
// email dispatcher link back to it, so a missing value is the
// single switch that turns off both features at once.
//
// RIFF_RATE_LIMIT flips the in-process rate limiter on. The
// knob is read here (and not on the Profile struct directly)
// so the env var name stays the operator-facing one while the
// profile type keeps its domain meaning.
func buildProfileFromEnv() *profile.Profile {
	p := &profile.Profile{
		InstanceURL: os.Getenv("RIFF_INSTANCE_URL"),
		// The forum's mount path travels with the profile so a forum
		// notification email can link at its discussion. It is the same env var
		// the module is mounted with, read here because the email dispatcher is
		// built before the module.
		ForumBasePath: envOr("RIFF_FORUM_BASE_PATH", flarum.DefaultBasePath),
	}
	if envBool("RIFF_RATE_LIMIT") {
		p.RateLimit = true
	}
	if envBool("RIFF_FRAMEWORK_RATE_LIMIT") {
		p.FrameworkRateLimit = true
	}
	// The trusted-proxy configuration is the ONE list of proxies whose
	// forwarding headers identify the client. It is read here because the
	// client-address resolver and PocketBase's own trusted-proxy setting
	// are both derived from it.
	p.TrustedProxies = envList("RIFF_TRUSTED_PROXIES")
	if envBool("RIFF_FTS") {
		p.FTS = true
	}
	return p
}
