package sitemap

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
)

// buildPath is upstream's rebuild route, relative to the module base path.
//
// Upstream registers it on the `api` route group (`DELETE /api/fof-sitemap/build`);
// a plugin route is always mounted under the forum, so the URL is
// `<basePath>/api/fof-sitemap/build` — the same mapping every other API path
// gets.
const buildPath = "/api/fof-sitemap/build"

// xmlContentType is what a sitemap is served as.
//
// Upstream's `XmlResponse` answers `application/xml`; the charset is spelled out
// because the document is UTF-8.
const xmlContentType = "application/xml; charset=utf-8"

// sitemapIndexHandler serves GET <basePath>/sitemap.xml.
//
// It is PUBLIC: a crawler has no account, and the whole point of the document is
// that it can be read anonymously. What it may CONTAIN is the guest's answer,
// decided by the build.
func (p *Plugin) sitemapIndexHandler(e *core.RequestEvent) error {
	snap, err := p.snapshotFor(e, siteOf(e, "/sitemap.xml"))
	if err != nil {
		return p.failBuild(e, err)
	}

	return e.Blob(http.StatusOK, xmlContentType, snap.index)
}

// sitemapSetHandler serves GET <basePath>/sitemap/<n>.xml.
//
// The `{set}` segment is the whole file name (`0.xml`), including the
// extension: Go's router will not match a wildcard in the middle of a segment,
// which is why the set URLs are `/sitemap/0.xml` rather than upstream's
// `/sitemap-0.xml` (see the package comment).
func (p *Plugin) sitemapSetHandler(e *core.RequestEvent) error {
	name := e.Request.PathValue("set")

	snap, err := p.snapshotFor(e, siteOf(e, "/sitemap/"+name))
	if err != nil {
		return p.failBuild(e, err)
	}

	index, ok := setIndex(name)
	if !ok || index >= len(snap.sets) {
		// A crawler that followed a stale index (one set fewer since the last
		// build) gets a 404, which is the honest answer: that file is gone.
		return e.NotFoundError("", nil)
	}

	return e.Blob(http.StatusOK, xmlContentType, snap.sets[index])
}

// robotsHandler serves GET <basePath>/robots.txt.
//
// Upstream's controller generates per request, because the file is small and
// always reflects the current settings; this does the same.
func (p *Plugin) robotsHandler(e *core.RequestEvent) error {
	where := siteOf(e, "/robots.txt")
	return e.String(http.StatusOK, renderRobots(p.robotsEntries(e.App, where)))
}

// buildHandler serves DELETE <basePath>/api/fof-sitemap/build and its POST twin.
//
// It is ADMIN-ONLY, because it walks the whole forum and replaces the document
// search engines read. It is registered for both verbs because the vendored
// frontend rewrites a DELETE into a POST with `X-HTTP-Method-Override` — the
// router matches the real method first, so a DELETE-only route is unreachable
// from the admin page. A plain POST (no override) is refused with a 405 rather
// than treated as a rebuild.
func (p *Plugin) buildHandler(e *core.RequestEvent) error {
	if api.EffectiveMethod(e) != http.MethodDelete {
		return api.WriteMethodError(e, api.RequireMethod(e, http.MethodDelete))
	}

	actor, err := api.CurrentActor(e)
	if err != nil || actor.User == nil || !actor.User.IsAdmin {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "You are not allowed to rebuild the sitemap.")
	}
	if err := api.VerifyCSRF(e); err != nil {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "The request could not be verified.")
	}

	where := siteOf(e, buildPath)

	// The rebuild REPLACES the cached document whatever the mode is: an
	// operator who presses the button wants the next request to serve the new
	// one.
	p.cache.mu.Lock()
	_, err = p.rebuildLocked(e.App, where, readSettings(e.App))
	p.cache.mu.Unlock()

	if err != nil {
		return p.failBuild(e, err)
	}

	return e.NoContent(http.StatusNoContent)
}

// snapshotFor returns the snapshot to serve.
//
// Runtime mode builds per request (upstream's `run`); every other mode serves a
// cached build, rebuilding when it is older than the configured window. The
// mutex makes the cache single-flight: concurrent requests during a rebuild wait
// for it rather than each starting one.
func (p *Plugin) snapshotFor(e *core.RequestEvent, where site) (*snapshot, error) {
	set := readSettings(e.App)
	if !set.cached() {
		return p.build(e.App, where, set)
	}

	p.cache.mu.Lock()
	defer p.cache.mu.Unlock()

	if p.cache.held != nil && p.now().Sub(p.cache.held.builtAt) < set.rebuildEvery() {
		return p.cache.held, nil
	}

	return p.rebuildLocked(e.App, where, set)
}

// rebuildLocked regenerates the snapshot and swaps it in.
//
// The CALLER holds `cache.mu`: three paths rebuild — the request that finds a
// stale snapshot, the admin's build route, and the periodic job — and they differ
// only in what made them decide to, which is why the decision and the rebuild are
// separate functions.
func (p *Plugin) rebuildLocked(app core.App, where site, set settings) (*snapshot, error) {
	snap, err := p.build(app, where, set)
	if err != nil {
		return nil, err
	}

	p.cache.held = snap
	p.recordBuildTime(app, snap.builtAt)

	return snap, nil
}

// recordBuildTime stores when the cached build completed.
//
// The admin page shows it (`fof-sitemap.last_build_time` from
// `app.data.settings`), which is why the value is a plain unix timestamp: the
// page parses it with `new Date(parseInt(timestamp) * 1000)`, upstream's own
// arithmetic.
//
// A failure is logged and swallowed: the sitemap is already built, and refusing
// to serve it because a bookkeeping row could not be written would be a worse
// answer than a stale "last built" line.
func (p *Plugin) recordBuildTime(app core.App, builtAt time.Time) {
	if app == nil {
		return
	}

	collection, err := app.FindCollectionByNameOrId(settingsCollection)
	if err != nil {
		return
	}

	record, err := app.FindFirstRecordByFilter(collection, "key = {:key}", map[string]any{"key": SettingLastBuildTime})
	if err != nil {
		record = core.NewRecord(collection)
		record.Set("key", SettingLastBuildTime)
	}
	record.Set("value", strconv.FormatInt(builtAt.Unix(), 10))

	if err := app.Save(record); err != nil && p.logger != nil {
		p.logger.Warn("sitemap: could not record the build time", "error", err.Error())
	}
}

// failBuild answers a build failure.
//
// It is a 500 rather than upstream's empty-body 404: a generation error is a
// server problem, and a 404 would tell a search engine the sitemap does not
// exist — which is the one thing an operator must not publish by accident.
func (p *Plugin) failBuild(e *core.RequestEvent, err error) error {
	if p.logger != nil {
		p.logger.Warn("sitemap: the build failed", "error", err.Error())
	}
	return e.InternalServerError("The sitemap could not be generated.", err)
}

// setIndex parses a set file name (`0.xml`) into its index.
func setIndex(name string) (int, bool) {
	if !strings.HasSuffix(name, ".xml") {
		return 0, false
	}
	number, err := strconv.Atoi(strings.TrimSuffix(name, ".xml"))
	if err != nil || number < 0 {
		return 0, false
	}
	return number, true
}

// scheduledRebuild refreshes the cached document on the plugin's cron job.
//
// It is the PERIODIC half of the cached mode: the request path
// (`snapshotFor`) rebuilds a stale snapshot when a crawler asks, and this keeps
// a running instance's snapshot current without one. Three cases do nothing, and
// each is a refusal to guess rather than a failure:
//
//   - **runtime mode** has no snapshot to refresh (every request builds);
//   - **nothing cached yet** — a process that just started has no snapshot, and
//     its first build must come from a REQUEST, because that is what carries the
//     origin and the mount path a sitemap's absolute URLs are made of. The next
//     request builds it, and every tick after that refreshes it;
//   - **the snapshot is still fresh**, which is the common case: a tick that does
//     nothing is the design, not an idle failure.
func (p *Plugin) scheduledRebuild(_ context.Context, app core.App) {
	set := readSettings(app)

	p.cache.mu.Lock()
	defer p.cache.mu.Unlock()

	if !sitemapRebuildDue(p.cache.held, set, p.now()) {
		return
	}

	// The site comes from the snapshot: the cron has no request, and the
	// origin and mount path of the last build are what the next one must use
	// (see `snapshot.site`).
	if _, err := p.rebuildLocked(app, p.cache.held.site, set); err != nil {
		if p.logger != nil {
			p.logger.Warn("sitemap: the scheduled rebuild failed", "error", err.Error())
		}
	}
}

// sitemapRebuildDue reports whether the cached snapshot needs rebuilding.
//
// It is the whole decision, pulled out of the job so it can be tested without a
// clock: the job itself is only "lock, ask, build, swap".
func sitemapRebuildDue(held *snapshot, set settings, now time.Time) bool {
	if held == nil {
		// Nothing cached: the first build belongs to the request that knows
		// where the forum is published, not to a job with no request.
		return false
	}
	if !set.cached() {
		// Runtime mode builds per request, so there is nothing to refresh —
		// and building here would create a snapshot nothing reads.
		return false
	}

	return now.Sub(held.builtAt) >= set.rebuildEvery()
}
