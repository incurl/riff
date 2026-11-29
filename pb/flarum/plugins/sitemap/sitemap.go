// Package sitemap is the forum's sitemap plugin.
//
// It mirrors upstream Flarum's `fof/sitemap` extension
// (https://github.com/FriendsOfFlarum/sitemap): an XML sitemap for the
// discussions, tags and accounts an anonymous visitor can read, a
// standards-shaped robots.txt that points a crawler at it, and the settings an
// operator needs to shape both.
//
// The server half is upstream's, contract for contract:
//
//   - `GET <basePath>/sitemap.xml` serves a SITEMAP INDEX, even when it holds a
//     single set, because that is the URL robots.txt advertises and the URL a
//     crawler is told about once.
//   - `GET <basePath>/sitemap/<n>.xml` serves one set of at most 50000 URLs
//     (`UrlSet::AMOUNT_LIMIT`), and each `<url>` carries `<loc>`, `<lastmod>`,
//     and `<changefreq>`/`<priority>` only when the operator turned those on
//     (`fof-sitemap.include_changefreq` / `fof-sitemap.include_priority`) —
//     upstream emits neither by default.
//   - `GET <basePath>/robots.txt` serves the generated file: one `User-agent: *`
//     block (`/admin`, `/api`, the sign-in and account paths), a `Disallow` per
//     entry the operator excluded, and a `Sitemap:` line.
//   - `DELETE <basePath>/api/fof-sitemap/build` rebuilds the cached sitemap on
//     demand (plus the POST twin this port's frontend needs, see Register).
//
// # The resources, in upstream's order
//
//	StaticUrls  the forum index ("/") — priority 0.3, daily; and the tags index
//	            when the tags extension is on and tags are not excluded
//	Discussion  guest-visible discussions — priority 0.9, CHANGEFREQ BY AGE
//	Tag         guest-visible tags with enough discussions — priority 0.5
//	User        accounts with enough comments — priority 0.5, CHANGEFREQ BY AGE
//
// `fof/pages` is not ported (this forum has no pages extension), so upstream's
// `Page` resource has no counterpart and is omitted rather than stubbed.
//
// # What "guest-visible" means, and why it is the whole safety story
//
// A sitemap is a list of URLs handed to an anonymous crawler, so every resource
// here asks the GUEST's question, not the request's: if the guest group cannot
// `viewForum`, the sitemap contains only the static URLs (a private forum must
// not publish its discussion slugs), hidden discussions are skipped, and a
// restricted tag is skipped. That is also why the sitemap is generated from the
// collections rather than from the API's own listings: a listing is per-caller,
// and this document has exactly one caller.
//
// # Where this port differs from upstream (and why)
//
//   - **No disk store, no queue, no build lease — a cron job instead.**
//     Upstream's cached mode writes `sitemap-N.xml` files through a filesystem
//     disk, publishes the index last, prunes surplus sets under a renewable
//     cache lock and can queue the work. This port runs one binary, so the
//     cached snapshot lives in MEMORY (`snapshot`) and is replaced whole: there
//     is nothing to prune, nothing to publish atomically and no lease to renew.
//     The refresh is a DECLARED CRON JOB (`plugin.CronTask`, installed by the
//     module on PocketBase's own scheduler as `fof-sitemap:rebuild`) that fires
//     every ten minutes and rebuilds only when the snapshot is older than
//     `fof-sitemap.frequency` (hourly / 12h / daily). The request path in
//     `snapshotFor` stays as the bootstrap and the safety net: a process that
//     just started has no snapshot, and only a request knows the origin and
//     mount path a sitemap's absolute URLs are built from.
//   - **The set URL is `/sitemap/<n>.xml`, not `/sitemap-<n>.xml`.** Go's
//     `http.ServeMux` panics on a wildcard that is not a whole path segment
//     (`bad wildcard segment (must start with '{')`), so upstream's
//     `/sitemap-{id}.xml` is a pattern this router cannot express. Only the
//     index names the sets, so a crawler never hard-codes the spelling.
//   - **The threshold settings are honoured, `riskyPerformanceImprovements` is
//     not declared.** That switch trims the SELECT list of upstream's Eloquent
//     queries; this port's queries select what they need, so a switch for it
//     would be a control that changes nothing.
//   - **`robots.txt` also disallows `/_/`.** Upstream only knows Flarum's own
//     admin path. riff's PocketBase dashboard lives at `/_/` on the host, and a
//     forum robots.txt served at the host root is the only place that can say so.
//
// The package is a Go plugin (`plugin.Plugin`): it declares its settings, its
// routes, its forum-document attributes and its admin bundle through the
// module's extenders, and it mounts nothing outside the forum's base path.
package sitemap

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"
)

// PluginID is the plugin's id.
//
// It is upstream's, so an operator's `extensions_enabled` entry and the
// `fof-sitemap.*` setting keys mean the same thing here. The flattened form
// (`fof-sitemap`) is what the admin app keys the extension by, and it is also
// the id the admin bundle registers itself under — the two must match or the
// settings page is unreachable.
const PluginID = "fof/sitemap"

// Version is the plugin's version.
const Version = "1.0.0"

// CronRebuildID is the periodic job's id within the plugin.
//
// The module installs it as `<flattened plugin id>:<this>` — `fof-sitemap:rebuild`
// — so the app's cron and its logs name the plugin the schedule belongs to.
const CronRebuildID = "rebuild"

// CronRebuildSchedule is how often the cached snapshot is CHECKED.
//
// It is a check, not a build: the job reads `fof-sitemap.frequency` and rebuilds
// only when the snapshot is older than that window, so the tick costs a settings
// read and a comparison. Ten minutes is inside every window the setting offers
// (an hour at the shortest), so a rebuild lands within ten minutes of its
// boundary and an idle instance does no work at all.
const CronRebuildSchedule = "*/10 * * * *"

// Plugin is the sitemap plugin.
type Plugin struct {
	// manifest is the plugin's manifest.
	manifest plugin.Manifest
	// discussions, posts, tags and users are the physical collection
	// names, resolved once at Register time because the host chooses the
	// prefix.
	discussions string
	posts       string
	tags        string
	users       string
	// permissions answers the GUEST's question: whether an anonymous
	// visitor may read the forum at all, which decides whether any forum
	// content is publishable.
	permissions domain.PermissionChecker
	// logger records the two failures that must not be silent: a build that
	// could not finish, and a bookkeeping write that could not land.
	logger *slog.Logger
	// cache holds the built snapshot for the cached modes.
	cache cache
	// now is the clock, overridable in tests.
	now func() time.Time
}

// New returns the sitemap plugin.
func New() *Plugin {
	return &Plugin{
		manifest: plugin.Manifest{
			ID:          PluginID,
			Name:        "Sitemap",
			Version:     Version,
			CoreRequire: ">=2.0.0",
			Deps:        []string{},
			BackendKind: plugin.BackendStaticGo,
			Icon: plugin.Icon{
				BackgroundColor: "#e8a33d",
				Glyph:           "fas fa-sitemap",
			},
		},
		now: time.Now,
	}
}

// Manifest describes the plugin.
func (p *Plugin) Manifest() plugin.Manifest { return p.manifest }

// cache holds the built snapshot for the cached modes.
type cache struct {
	// mu serialises builds, so two concurrent requests do not both walk the
	// forum. A single binary has no cache lock to lean on (upstream's disk
	// mode uses one), and a mutex is what "one builder at a time" means here.
	mu sync.Mutex
	// held is the last built snapshot, nil until the first build.
	held *snapshot
}

// Register declares the plugin's extenders.
func (p *Plugin) Register(_ context.Context, ext *plugin.Extenders) error {
	p.discussions = ext.Registry.Physical("discussions")
	p.posts = ext.Registry.Physical("posts")
	p.tags = ext.Registry.Physical("tags")
	p.users = repository.SharedUsersCollection

	// The permission checker answers the guest question. A plugin has no
	// request of its own here, so it resolves the service the module bound
	// rather than asking through `api.Can` (which answers for whoever makes
	// the current request — and the caller of a sitemap is a crawler with no
	// account at all).
	p.permissions = resolvePermissions(ext)
	p.logger = ext.Logger

	ext.AddSettings(plugin.SettingsSchema{Fields: settingFields()})

	// The sitemap and robots routes. Their PATHS are upstream's, mounted
	// under this module's base path — the same mapping `/api/` gets.
	ext.AddRoute(plugin.RouteDef{
		Method:  http.MethodGet,
		Path:    "/sitemap.xml",
		Handler: p.sitemapIndexHandler,
	})
	ext.AddRoute(plugin.RouteDef{
		Method:  http.MethodGet,
		Path:    "/sitemap/{set}",
		Handler: p.sitemapSetHandler,
	})
	ext.AddRoute(plugin.RouteDef{
		Method:  http.MethodGet,
		Path:    "/robots.txt",
		Handler: p.robotsHandler,
	})

	// The rebuild route, for both verbs.
	//
	// Upstream registers DELETE only, and the vendored frontend rewrites a
	// DELETE into a POST carrying `X-HTTP-Method-Override` — PocketBase bakes
	// the method into the route pattern, so a DELETE-only route is
	// UNREACHABLE from the admin page (the same trap the like toggle and the
	// poll vote route each paid for). The POST twin resolves the effective
	// method and refuses a plain POST.
	ext.AddRoute(plugin.RouteDef{
		Method:  http.MethodDelete,
		Path:    buildPath,
		Handler: p.buildHandler,
	})
	ext.AddRoute(plugin.RouteDef{
		Method:  http.MethodPost,
		Path:    buildPath,
		Handler: p.buildHandler,
	})

	// The three facts the admin page branches on. They are admin-only, and an
	// invisible field is ABSENT rather than null — the page reads
	// `app.forum.attribute(...)` and expects `undefined` for a non-admin.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: "forums",
		Name:     "fof-sitemap.usersIndexAvailable",
		Visible:  func(req *plugin.AttributeRequest) bool { return req.IsAdmin },
		Value: func(context.Context, *plugin.AttributeRequest) (any, error) {
			// The users resource is always registered in this port, so the
			// settings that shape it are always worth showing.
			return true, nil
		},
	})
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: "forums",
		Name:     "fof-sitemap.modeChoice",
		Visible:  func(req *plugin.AttributeRequest) bool { return req.IsAdmin },
		Value: func(context.Context, *plugin.AttributeRequest) (any, error) {
			// Both modes are supported, so the operator may choose.
			return true, nil
		},
	})
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: "forums",
		Name:     "fof-sitemap.showBuildButton",
		Visible:  func(req *plugin.AttributeRequest) bool { return req.IsAdmin },
		Value: func(_ context.Context, req *plugin.AttributeRequest) (any, error) {
			// The build button only means something when a build is cached:
			// in runtime mode every request builds, so there is nothing to
			// rebuild. Upstream publishes the same predicate.
			return readSettings(req.App).cached(), nil
		},
	})

	// The periodic rebuild. It exists so a CACHED document is refreshed ahead of
	// the request that would otherwise do it: the request path in
	// `snapshotFor` still rebuilds a stale snapshot (a process that just
	// started has none), and the cron keeps a running one current without
	// waiting for a crawler.
	ext.AddCron(plugin.CronTask{
		ID:       CronRebuildID,
		Schedule: CronRebuildSchedule,
		Run:      p.scheduledRebuild,
	})

	// The admin page. There is no forum bundle: the sitemap is served by the
	// server, and upstream ships no forum-app code either.
	ext.AddAsset(plugin.AssetBundle{
		PluginID: PluginID,
		Version:  Version,
		Admin:    "plugins/sitemap/admin.js",
		CSS:      "plugins/sitemap/style.css",
	})

	return nil
}

// Boot runs the plugin's startup work.
func (*Plugin) Boot(_ context.Context, _ *plugin.Extenders) error { return nil }

// Shutdown releases the plugin's resources.
func (*Plugin) Shutdown(_ context.Context, _ *plugin.Extenders) error { return nil }
