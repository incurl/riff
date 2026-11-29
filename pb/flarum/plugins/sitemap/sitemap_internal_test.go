package sitemap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/tools/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/plugin"
)

// The plugin's pure half: the settings' shape handling, the XML writers, the
// robots renderer and the set-name parser.
//
// They are tested here rather than through the HTTP surface because each one has
// a rule a route test would only reach by accident — the `types.JSONRaw` trap in
// the settings reader, the opt-in gating of `<priority>`, the ORDER of the
// robots groups.

// TestSettingHelpers_ReadEveryStoredShape pins the settings reader against the
// shapes the settings table can hand back.
//
// The column is a PocketBase JSON field, so a stored value arrives as raw JSON
// bytes (`types.JSONRaw`), not as a Go string or bool — a reader that only
// handles `string` reads EVERY setting as unset, which is how "the setting is not
// read" looks: the form saves it, the server ignores it.
func TestSettingHelpers_ReadEveryStoredShape(t *testing.T) {
	assert.Equal(t, "cache", textOr("cache", "run"))
	assert.Equal(t, "cache", textOr(types.JSONRaw(`"cache"`), "run"))
	assert.Equal(t, "daily", textOr(nil, "daily"))
	assert.Equal(t, "daily", textOr("   ", "daily"), "a blank setting is unset")

	assert.True(t, boolOr(types.JSONRaw(`true`), false))
	assert.True(t, boolOr("1", false))
	assert.False(t, boolOr(types.JSONRaw(`false`), true))
	assert.True(t, boolOr(nil, true), "an unset boolean keeps the default")

	assert.Equal(t, 7, thresholdOr(types.JSONRaw(`7`), 5))
	assert.Equal(t, 7, thresholdOr("7", 5))
	assert.Equal(t, 5, thresholdOr(types.JSONRaw(`"not a number"`), 5))
	assert.Equal(t, 5, thresholdOr(types.JSONRaw(`-3`), 5), "a negative threshold is not a threshold")
}

// TestSettings_TheModesMatchUpstream pins the one predicate that changes how the
// document is produced.
//
// Upstream only ever tests for `run` (`DeployProvider`), so a legacy `cache`, a
// `cache-disk` or any value this port does not know means CACHED — an upgraded
// operator keeps the behaviour they chose.
func TestSettings_TheModesMatchUpstream(t *testing.T) {
	assert.False(t, settings{mode: modeRun}.cached())
	assert.False(t, settings{}.cached(), "an unset mode is upstream's default")
	assert.True(t, settings{mode: modeMultiFile}.cached())
	assert.True(t, settings{mode: "cache"}.cached())
	assert.True(t, settings{mode: "cache-disk"}.cached())
	assert.True(t, settings{mode: "anything-else"}.cached())

	assert.Equal(t, time.Hour, settings{frequency: "hourly"}.rebuildEvery())
	assert.Equal(t, 12*time.Hour, settings{frequency: "twice-daily"}.rebuildEvery())
	assert.Equal(t, 24*time.Hour, settings{frequency: "daily"}.rebuildEvery())
	assert.Equal(t, 24*time.Hour, settings{frequency: ""}.rebuildEvery())
	assert.Equal(t, 24*time.Hour, settings{frequency: "fortnightly"}.rebuildEvery(),
		"an unknown frequency must not disable the window")
}

// TestSetIndex_ParsesTheSetFileName pins the parser the set route relies on.
func TestSetIndex_ParsesTheSetFileName(t *testing.T) {
	for name, want := range map[string]int{"0.xml": 0, "3.xml": 3, "12.xml": 12} {
		index, ok := setIndex(name)
		assert.True(t, ok, name)
		assert.Equal(t, want, index, name)
	}

	for _, name := range []string{"", "0", "0.xml.gz", "x.xml", "-1.xml", "0.XML"} {
		_, ok := setIndex(name)
		assert.False(t, ok, "a name that is not a set must be refused: %q", name)
	}
}

// TestRenderURLSet_MatchesUpstreamsShape pins the document a crawler reads.
func TestRenderURLSet_MatchesUpstreamsShape(t *testing.T) {
	urls := []urlEntry{
		{
			loc:        "https://example.com/forum/d/a&b",
			lastMod:    time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC),
			changeFreq: "daily",
			priority:   "0.9",
		},
		{loc: "https://example.com/forum/t/quiet"},
	}

	plain := string(renderURLSet(urls, settings{}))

	assert.True(t, strings.HasPrefix(plain, `<?xml version="1.0" encoding="UTF-8"?>`+"\n"), plain)
	assert.Contains(t, plain, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">`)
	assert.Contains(t, plain, `<loc>https://example.com/forum/d/a&amp;b</loc>`,
		"element text is escaped, or the document is not well-formed: %s", plain)
	assert.Contains(t, plain, `<lastmod>2026-11-29T10:00:00+00:00</lastmod>`,
		"the timestamp is Carbon's W3C form, not RFC 3339's Z: %s", plain)
	assert.NotContains(t, plain, "<changefreq>", "off by default")
	assert.NotContains(t, plain, "<priority>", "off by default")
	assert.NotContains(t, plain, "\n  ", "upstream writes no indentation")
	assert.True(t, strings.HasSuffix(plain, "</urlset>"))

	switched := string(renderURLSet(urls, settings{includePriority: true, includeChangeFreq: true}))

	assert.Contains(t, switched, "<changefreq>daily</changefreq>")
	assert.Contains(t, switched, "<priority>0.9</priority>")
}

// TestRenderIndex_NamesEverySet pins the index, which is the only document a
// crawler is told about by URL.
func TestRenderIndex_NamesEverySet(t *testing.T) {
	built := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	index := string(renderIndex(2, "https://example.com/forum/sitemap", built))

	assert.Contains(t, index, `<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	assert.Contains(t, index, `<loc>https://example.com/forum/sitemap/0.xml</loc>`)
	assert.Contains(t, index, `<loc>https://example.com/forum/sitemap/1.xml</loc>`)
	assert.Equal(t, 2, strings.Count(index, "<sitemap>"))
	assert.Contains(t, index, `<lastmod>2026-11-29T10:00:00+00:00</lastmod>`)
}

// TestRobots_OneGroupAndTheSitemapLast pins the file's structure.
//
// A crawler reads robots.txt as groups of rules per user agent, so every `*`
// rule belongs in ONE group, and the `Sitemap:` directive is global — it is not
// part of a group, and it goes last.
func TestRobots_OneGroupAndTheSitemapLast(t *testing.T) {
	where := site{origin: "https://example.com", basePath: "/forum"}

	body := renderRobots([]robotsRule{
		{userAgent: "*", disallow: where.basePath + "/admin"},
		{userAgent: "*", disallow: where.basePath + "/api"},
		{sitemap: where.absolute("/sitemap.xml")},
	})

	assert.Equal(t, "User-agent: *\nDisallow: /forum/admin\nDisallow: /forum/api\n\nSitemap: https://example.com/forum/sitemap.xml\n", body,
		"the rendered file is the contract")

	// A named agent gets its own group, in the order it was first seen.
	grouped := renderRobots([]robotsRule{
		{userAgent: "*", disallow: "/private"},
		{userAgent: "Googlebot", crawlDelay: "10"},
		{userAgent: "*", allow: "/public"},
	})

	assert.True(t, strings.HasPrefix(grouped, "User-agent: *\nDisallow: /private\nAllow: /public\n\n"), grouped)
	assert.Contains(t, grouped, "User-agent: Googlebot\nCrawl-delay: 10\n\n")
}

// TestChangeFrequency_MapsAgeToTheProtocolValues pins upstream's two ladders.
func TestChangeFrequency_MapsAgeToTheProtocolValues(t *testing.T) {
	assert.Equal(t, "hourly", discussionChangeFrequency(time.Hour))
	assert.Equal(t, "daily", discussionChangeFrequency(3*24*time.Hour))
	assert.Equal(t, "weekly", discussionChangeFrequency(14*24*time.Hour))
	assert.Equal(t, "monthly", discussionChangeFrequency(90*24*time.Hour))

	assert.Equal(t, "weekly", userChangeFrequency(24*time.Hour))
	assert.Equal(t, "monthly", userChangeFrequency(20*24*time.Hour))
	assert.Equal(t, "yearly", userChangeFrequency(200*24*time.Hour))
}

// TestSettingFields_EveryFieldIsRenderable pins the schema against the admin
// application's vocabulary: a type it cannot render is a setting an operator
// cannot edit.
func TestSettingFields_EveryFieldIsRenderable(t *testing.T) {
	fields := settingFields()

	require.Len(t, fields, 8)

	for _, field := range fields {
		assert.Contains(t, []string{"bool", "number", "select"}, field.Type, field.Key)
		assert.NotEmpty(t, field.Label, field.Key)
		assert.NotNil(t, field.Default, field.Key)
		assert.True(t, strings.HasPrefix(field.Key, "fof-sitemap."),
			"the key is upstream's: %s", field.Key)

		if field.Type == "select" {
			assert.NotEmpty(t, field.Options, field.Key)
		}
	}
}

// TestSitemapRebuildDue_RefusesToGuess pins the cron's decision.
//
// The job fires on a schedule whatever is going on, so the three "do nothing"
// cases are the design: runtime mode has no snapshot to refresh, a process with
// no snapshot must let a REQUEST build the first one (only a request knows the
// origin and mount path a sitemap's absolute URLs need), and a fresh snapshot is
// the common case.
func TestSitemapRebuildDue_RefusesToGuess(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	held := &snapshot{builtAt: now.Add(-30 * time.Minute)}

	assert.False(t, sitemapRebuildDue(nil, settings{mode: modeMultiFile}, now),
		"a process with no snapshot leaves the first build to a request")
	assert.False(t, sitemapRebuildDue(held, settings{mode: modeRun}, now),
		"runtime mode has nothing to refresh")
	assert.False(t, sitemapRebuildDue(held, settings{mode: modeMultiFile, frequency: "daily"}, now),
		"thirty minutes is inside a daily window")

	assert.True(t, sitemapRebuildDue(held, settings{mode: modeMultiFile, frequency: "hourly"}, now.Add(31*time.Minute)),
		"an hour and a minute old is past an hourly window")
	assert.True(t, sitemapRebuildDue(
		&snapshot{builtAt: now.Add(-25 * time.Hour)},
		settings{mode: modeMultiFile, frequency: "daily"},
		now,
	), "a day-old snapshot is due")

	assert.False(t, sitemapRebuildDue(held, settings{mode: modeMultiFile, frequency: "hourly"}, now),
		"not yet")
	assert.True(t, sitemapRebuildDue(
		&snapshot{builtAt: now.Add(-time.Hour)},
		settings{mode: modeMultiFile, frequency: "hourly"},
		now,
	), "exactly one window old is due")
}

// TestRegister_DeclaresThePeriodicRebuild pins the plugin's schedule.
//
// The module installs whatever a plugin declares, so the declaration IS the
// contract: an id, a five-field expression, and a run function.
func TestRegister_DeclaresThePeriodicRebuild(t *testing.T) {
	ext := plugin.NewExtenders()
	ext.Registry = stubRegistry{}

	require.NoError(t, New().Register(context.Background(), ext))

	tasks := ext.CronTasks()
	require.Len(t, tasks, 1, "the sitemap declares exactly one schedule")

	assert.Equal(t, CronRebuildID, tasks[0].ID)
	assert.Equal(t, CronRebuildSchedule, tasks[0].Schedule)
	assert.NotNil(t, tasks[0].Run)
}

// stubRegistry answers the plugin's collection-name lookups.
type stubRegistry struct{}

// Physical returns a plausible collection name.
func (stubRegistry) Physical(logical string) string { return "forum_" + logical }

// ExtensionPhysical returns a plausible plugin-owned collection name.
func (stubRegistry) ExtensionPhysical(_, entity string) string {
	return "forum_" + entity
}
