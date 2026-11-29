package flarum

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugins/sitemap"
)

// The Sitemap plugin, end to end.
//
// It is upstream `fof/sitemap`'s server half, so these tests are the alignment
// contract: the index at `sitemap.xml`, a set per 50000 URLs, robots.txt that
// names the index, the settings that shape both, and — the part with a leak
// behind it — that the document only ever contains what an ANONYMOUS visitor can
// open.

// sitemapIndex fetches the index and returns its body.
func sitemapIndex(t *testing.T, handler http.Handler) string {
	t.Helper()

	recorder := do(t, handler, http.MethodGet, "/forum/sitemap.xml", "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	return recorder.Body.String()
}

// sitemapSet fetches one set and returns its body.
func sitemapSet(t *testing.T, handler http.Handler, name string) string {
	t.Helper()

	recorder := do(t, handler, http.MethodGet, "/forum/sitemap/"+name, "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	return recorder.Body.String()
}

// TestSitemap_TheIndexNamesTheSets pins the documents' shape.
//
// The index is always served, even for a single set: robots.txt advertises ONE
// url, and the set count changes between builds, so the index is the stable
// entry point a crawler is told about.
func TestSitemap_TheIndexNamesTheSets(t *testing.T) {
	app, handler := newTestForum(t)

	discussionID, _ := seedDiscussion(t, app, "Indexed", "hello")
	discussion, err := app.FindRecordById(mustCollection(t, app, "forum_discussions"), discussionID)
	require.NoError(t, err)

	index := sitemapIndex(t, handler)

	assert.Contains(t, index, `<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`,
		"the index must be a sitemapindex: %s", index)
	assert.Contains(t, index, "/forum/sitemap/0.xml",
		"the index must name the first set: %s", index)

	set := sitemapSet(t, handler, "0.xml")

	assert.Contains(t, set, `xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"`)
	assert.Contains(t, set, "<loc>http://example.com/forum/</loc>",
		"the forum index must be the first URL: %s", set)
	assert.Contains(t, set, "/forum/d/"+discussion.GetString("slug"),
		"the discussion must be listed under its slug: %s", set)

	// Upstream emits neither by default, and a sitemap that carries them
	// unasked is noise a crawler is entitled to ignore.
	assert.NotContains(t, set, "<priority>")
	assert.NotContains(t, set, "<changefreq>")

	// A set the index does not name is a 404, which is the honest answer for
	// a crawler that remembered an older index.
	recorder := do(t, handler, http.MethodGet, "/forum/sitemap/9.xml", "", nil)
	assert.Equal(t, http.StatusNotFound, recorder.Code)
}

// TestSitemap_OnlyWhatAGuestCanReadIsListed pins the safety half.
//
// A sitemap is handed to a crawler that has no account, so a hidden discussion
// and a restricted tag must not appear in it — even when the caller of the
// request is an administrator.
func TestSitemap_OnlyWhatAGuestCanReadIsListed(t *testing.T) {
	app, handler := newTestForum(t)

	visibleID, _ := seedDiscussion(t, app, "Visible", "hello")
	hiddenID, _ := seedDiscussion(t, app, "Hidden", "hello")

	hidden, err := app.FindRecordById(mustCollection(t, app, "forum_discussions"), hiddenID)
	require.NoError(t, err)
	// Hiding a discussion is `state = "hidden"`, which the API's hide
	// mutation sets together with `hidden_at`.
	hidden.Set("state", domain.DiscussionHidden)
	hidden.Set("hidden_at", time.Now().UTC())
	require.NoError(t, app.Save(hidden))

	visible, err := app.FindRecordById(mustCollection(t, app, "forum_discussions"), visibleID)
	require.NoError(t, err)

	openTag := seedTag(t, app, "Open", "open")
	restrictedTag := seedTag(t, app, "Restricted", "restricted")
	require.NoError(t, setTagRestricted(t, app, restrictedTag.Id, true))

	// A tag is only worth indexing once it has discussions, so both get some.
	withCount(t, app, "forum_tags", openTag.Id, "discussion_count", 6)
	withCount(t, app, "forum_tags", restrictedTag.Id, "discussion_count", 6)

	set := sitemapSet(t, handler, "0.xml")

	assert.Contains(t, set, visible.GetString("slug"))
	assert.NotContains(t, set, hidden.GetString("slug"),
		"a hidden discussion must not be published to a crawler: %s", set)

	assert.Contains(t, set, "/forum/t/open")
	assert.NotContains(t, set, "/forum/t/restricted",
		"a restricted tag asks for a permission a crawler does not hold: %s", set)
}

// TestSitemap_APrivateForumPublishesOnlyItsFrontDoor pins the case the whole
// guest check exists for.
func TestSitemap_APrivateForumPublishesOnlyItsFrontDoor(t *testing.T) {
	app, handler := newTestForum(t)

	discussionID, _ := seedDiscussion(t, app, "Private", "hello")
	discussion, err := app.FindRecordById(mustCollection(t, app, "forum_discussions"), discussionID)
	require.NoError(t, err)

	// The guest group loses `viewForum`: the forum is now members-only.
	revokeGuestPermission(t, app, domain.PermissionViewForum)

	set := sitemapSet(t, handler, "0.xml")

	assert.Contains(t, set, "/forum/", "the front door is always listed")
	assert.NotContains(t, set, discussion.GetString("slug"),
		"a private forum must not publish its discussion slugs: %s", set)
}

// TestSitemap_TheThresholdsExcludeThinPages pins upstream's two "soft 404"
// guards: a profile with too few comments and a tag with too few discussions are
// left out.
func TestSitemap_TheThresholdsExcludeThinPages(t *testing.T) {
	app, handler := newTestForum(t)

	// Upstream's defaults are five; a test cannot seed five comments per
	// account cheaply, so the thresholds are lowered and the fixtures are
	// seeded ABOVE them.
	setForumSetting(t, app, sitemap.SettingUserThreshold, "0")
	setForumSetting(t, app, sitemap.SettingTagThreshold, "1")

	quiet := seedTag(t, app, "Quiet", "quiet")
	busy := seedTag(t, app, "Busy", "busy")
	withCount(t, app, "forum_tags", quiet.Id, "discussion_count", 1)
	withCount(t, app, "forum_tags", busy.Id, "discussion_count", 2)

	// A member with a comment: the discussion's first post is theirs.
	author, _ := memberSession(t, app, "sitemap_author")
	seedDiscussionWithAuthor(t, app, author.Id, "Counted", "hello")

	set := sitemapSet(t, handler, "0.xml")

	assert.Contains(t, set, "/forum/t/busy")
	assert.NotContains(t, set, "/forum/t/quiet",
		"a tag below the threshold is a thin page: %s", set)

	assert.Contains(t, set, "/forum/u/sitemap_author",
		"an account above the comment threshold is listed: %s", set)
}

// TestSitemap_PriorityAndChangeFreqAreOptIn pins that the two switches do what
// their names say.
func TestSitemap_PriorityAndChangeFreqAreOptIn(t *testing.T) {
	app, handler := newTestForum(t)

	seedDiscussion(t, app, "Switched", "hello")

	before := sitemapSet(t, handler, "0.xml")
	assert.NotContains(t, before, "<priority>")
	assert.NotContains(t, before, "<changefreq>")

	setForumSetting(t, app, sitemap.SettingIncludePriority, "1")
	setForumSetting(t, app, sitemap.SettingIncludeChangeFreq, "1")

	after := sitemapSet(t, handler, "0.xml")

	assert.Contains(t, after, "<priority>0.9</priority>",
		"a discussion carries upstream's 0.9 priority: %s", after)
	assert.Contains(t, after, "<changefreq>hourly</changefreq>",
		"a discussion touched today advertises an hourly crawl: %s", after)
}

// TestSitemap_RobotsPointsAtTheIndex pins the robots.txt contract.
func TestSitemap_RobotsPointsAtTheIndex(t *testing.T) {
	app, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/robots.txt", "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Header().Get("Content-Type"), "text/plain")

	body := recorder.Body.String()

	assert.True(t, strings.HasPrefix(body, "User-agent: *\n"), "one agent group first: %s", body)
	assert.Contains(t, body, "Disallow: /forum/admin\n")
	assert.Contains(t, body, "Disallow: /forum/api\n")
	assert.Contains(t, body, "Disallow: /forum/login\n")
	assert.Contains(t, body, "Disallow: /forum/settings\n")
	assert.Contains(t, body, "Sitemap: http://example.com/forum/sitemap.xml\n",
		"the sitemap is a global directive at the end: %s", body)
	assert.NotContains(t, body, "/forum/u/", "user profiles are not excluded by default")

	// The exclusions mirror the sitemap's own.
	setForumSetting(t, app, sitemap.SettingExcludeUsers, "1")
	setForumSetting(t, app, sitemap.SettingExcludeTags, "1")

	recorder = do(t, handler, http.MethodGet, "/forum/robots.txt", "", nil)
	body = recorder.Body.String()

	assert.Contains(t, body, "Disallow: /forum/u/\n")
	assert.Contains(t, body, "Disallow: /forum/t/\n")
	assert.Contains(t, body, "Disallow: /forum/tags\n")
}

// TestSitemap_TheBuildRouteIsAdminOnly pins the rebuild route's gate and the two
// spellings the frontend needs.
func TestSitemap_TheBuildRouteIsAdminOnly(t *testing.T) {
	app, handler := newTestForum(t)

	// A plain POST is not a rebuild: the frontend rewrites DELETE into
	// POST + `X-HTTP-Method-Override`, and a route that guessed would rebuild
	// on every stray POST.
	anonymous := do(t, handler, http.MethodPost, "/forum/api/fof-sitemap/build", "", nil)
	assert.Equal(t, http.StatusMethodNotAllowed, anonymous.Code,
		"a plain POST must be refused: %s", anonymous.Body.String())

	_, memberCookies := memberSession(t, app, "sitemap_member")
	recorder := doWithHeaders(t, handler, http.MethodDelete, "/forum/api/fof-sitemap/build", "", memberCookies,
		map[string]string{"X-CSRF-Token": "csrf-token"})
	assert.Equal(t, http.StatusForbidden, recorder.Code,
		"a member may not rebuild the sitemap: %s", recorder.Body.String())

	adminCookies := testSuperuser(t, app)
	recorder = doWithHeaders(t, handler, http.MethodPost, "/forum/api/fof-sitemap/build", "", adminCookies,
		map[string]string{
			"X-HTTP-Method-Override": http.MethodDelete,
			"X-CSRF-Token":           "csrf-token",
		})
	require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())

	// The build records when it completed, which the admin page shows.
	stored, err := app.FindFirstRecordByFilter("forum_settings", "key = {:key}",
		map[string]any{"key": sitemap.SettingLastBuildTime})
	require.NoError(t, err, "the build must record its time")
	assert.NotEmpty(t, stored.GetString("value"))
}

// TestSitemap_CachedModeReusesTheSnapshot pins the cached mode's point: a second
// request does not rebuild.
func TestSitemap_CachedModeReusesTheSnapshot(t *testing.T) {
	app, handler := newTestForum(t)

	setForumSetting(t, app, sitemap.SettingMode, "multi-file")

	first := sitemapSet(t, handler, "0.xml")

	// A discussion created AFTER the build must not appear in a cached
	// document until the next build: that is what "cached" means.
	seedDiscussion(t, app, "AfterTheBuild", "hello")

	second := sitemapSet(t, handler, "0.xml")
	assert.Equal(t, first, second, "a cached set must be served unchanged")
}

// TestSitemap_TheAdminPayloadCarriesItsSettings pins the server halves the admin
// page reads: the eight settings with upstream's defaults, and the three
// attributes it branches on.
func TestSitemap_TheAdminPayloadCarriesItsSettings(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)

	shell := do(t, handler, http.MethodGet, "/forum/admin", "", adminCookies)
	require.Equal(t, http.StatusOK, shell.Code, shell.Body.String())

	settings := adminSettingsOf(t, shell.Body.String())

	assert.Equal(t, "run", settings[sitemap.SettingMode])
	assert.Equal(t, "daily", settings[sitemap.SettingFrequency])
	assert.Equal(t, "0", settings[sitemap.SettingExcludeUsers])
	assert.Equal(t, "0", settings[sitemap.SettingExcludeTags])
	assert.Equal(t, "5", settings[sitemap.SettingUserThreshold])
	assert.Equal(t, "5", settings[sitemap.SettingTagThreshold])
	assert.Equal(t, "0", settings[sitemap.SettingIncludePriority])
	assert.Equal(t, "0", settings[sitemap.SettingIncludeChangeFreq])

	forum := forumAttributesOf(t, do(t, handler, http.MethodGet, "/forum/api", "", adminCookies).Body.String())

	assert.Equal(t, true, forum["fof-sitemap.modeChoice"])
	assert.Equal(t, true, forum["fof-sitemap.usersIndexAvailable"])
	assert.Equal(t, false, forum["fof-sitemap.showBuildButton"],
		"runtime mode has nothing to rebuild, so the button is hidden")

	// A guest gets the forum document too — without the admin fields.
	guest := forumAttributesOf(t, do(t, handler, http.MethodGet, "/forum/api", "", nil).Body.String())
	assert.NotContains(t, guest, "fof-sitemap.modeChoice")
}

// withCount sets a numeric column on a record.
//
// It is how the fixtures give a tag a `discussion_count` (the tag's own counter,
// which a real reply maintains) without seeding a discussion per tag.
func withCount(t *testing.T, app core.App, collectionName, id, field string, value int) {
	t.Helper()

	record, err := app.FindRecordById(mustCollection(t, app, collectionName), id)
	require.NoError(t, err)

	record.Set(field, value)
	require.NoError(t, app.Save(record))
}

// revokeGuestPermission removes one permission from the guest group.
//
// It is how a test makes the forum private: the guest group's rows are what an
// anonymous caller holds, so deleting one is exactly what an operator does by
// unticking it in the admin permission grid.
func revokeGuestPermission(t *testing.T, app core.App, permission string) {
	t.Helper()

	records, err := app.FindRecordsByFilter(mustCollection(t, app, "forum_permissions"),
		"group = {:group} && permission = {:permission}", "", 0, 0,
		map[string]any{"group": domain.GroupGuestID, "permission": permission})
	require.NoError(t, err)
	require.NotEmpty(t, records, "the guest group should hold %q by default", permission)

	for _, record := range records {
		require.NoError(t, app.Delete(record))
	}
}

// TestSitemap_ThePeriodicRebuildIsScheduled pins the module's half of the
// schedule.
//
// A plugin cannot register a cron job itself — `Boot` gets extenders, not the app
// — so it DECLARES one and the module installs it while mounting. That wiring is
// invisible from either side alone: this asserts the app's own cron carries the
// job, under the plugin's flattened id, with the declared expression.
func TestSitemap_ThePeriodicRebuildIsScheduled(t *testing.T) {
	app, _ := newTestForum(t)

	wantID := "fof-sitemap:" + sitemap.CronRebuildID

	var found bool
	for _, job := range app.Cron().Jobs() {
		if job.Id() != wantID {
			continue
		}

		found = true
		assert.Equal(t, sitemap.CronRebuildSchedule, job.Expression(),
			"the installed schedule is the one the plugin declared")
	}

	require.True(t, found, "the sitemap's rebuild job must be on the app's cron: %v", cronIDs(app))
}

// cronIDs lists the app cron's job ids, for a failure message.
func cronIDs(app core.App) []string {
	jobs := app.Cron().Jobs()

	ids := make([]string, 0, len(jobs))
	for _, job := range jobs {
		ids = append(ids, job.Id())
	}

	return ids
}
