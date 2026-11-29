package sitemap

import (
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// The settings, keyed exactly as upstream keys them.
//
// The keys are upstream's and NOT namespaced to `riff/`, because the plugin id
// is `fof/sitemap`: an operator who moved from Flarum keeps the values they
// saved, and the admin bundle registers the very same strings.
const (
	// SettingMode picks runtime generation or a cached build.
	SettingMode = "fof-sitemap.mode"
	// SettingFrequency is how often a cached build is refreshed.
	SettingFrequency = "fof-sitemap.frequency"
	// SettingExcludeUsers drops the user profiles from the sitemap.
	SettingExcludeUsers = "fof-sitemap.excludeUsers"
	// SettingExcludeTags drops the tag pages from the sitemap.
	SettingExcludeTags = "fof-sitemap.excludeTags"
	// SettingUserThreshold is how many comments a profile needs to be listed.
	SettingUserThreshold = "fof-sitemap.model.user.comments.minimum_item_threshold"
	// SettingTagThreshold is how many discussions a tag needs to be listed.
	SettingTagThreshold = "fof-sitemap.model.tags.discussion.minimum_item_threshold"
	// SettingIncludePriority emits `<priority>` per URL.
	SettingIncludePriority = "fof-sitemap.include_priority"
	// SettingIncludeChangeFreq emits `<changefreq>` per URL.
	SettingIncludeChangeFreq = "fof-sitemap.include_changefreq"
	// SettingLastBuildTime records when the cached build last completed.
	//
	// It is WRITTEN by the builder and read by the admin page out of
	// `app.data.settings`, and it is deliberately NOT declared in the settings
	// schema: the schema is the list of settings the SERVER READS, and a
	// declared-but-unread key is a form field that changes nothing (the
	// settings contract test enforces exactly that). A stored row still
	// reaches the admin page, because the payload merges every stored setting.
	SettingLastBuildTime = "fof-sitemap.last_build_time"
)

// The defaults, which are upstream's.
const (
	// modeRun generates on every request (upstream's default).
	modeRun = "run"
	// modeMultiFile is upstream's name for a cached build.
	//
	// Upstream's UI writes `multi-file` and normalises the older `cache` and
	// `cache-disk` values to it on screen; the server only ever tests for
	// `run`, so every other value — including a legacy one an upgraded
	// operator still has stored — means CACHED.
	modeMultiFile = "multi-file"
	// defaultFrequency is upstream's `daily`.
	defaultFrequency = "daily"
	// defaultUserThreshold and defaultTagThreshold are upstream's two
	// "soft 404" guards: five items.
	defaultUserThreshold = 5
	defaultTagThreshold  = 5
)

// settingsCollection holds the forum's settings, one row per key.
const settingsCollection = "forum_settings"

// settings is the plugin's view of the operator's choices.
type settings struct {
	mode              string
	frequency         string
	excludeUsers      bool
	excludeTags       bool
	userThreshold     int
	tagThreshold      int
	includePriority   bool
	includeChangeFreq bool
}

// cached reports whether the sitemap is built ahead of requests.
//
// It is upstream's test (`DeployProvider`: `$mode === 'run'` → in-memory,
// anything else → the disk deploy), so a stored value this port does not know
// cannot silently fall back to generating on every request. An EMPTY mode is the
// DEFAULT — upstream's settings repository answers `run` for an unset key — and a
// zero `settings` value must therefore mean runtime, not "cached because it is
// not the string run".
func (s settings) cached() bool { return s.mode != "" && s.mode != modeRun }

// rebuildEvery is how long a cached build is trusted.
//
// Upstream drives its build from a scheduler, so this setting is a cron
// expression there; here it is the snapshot's age. The two mean the same thing
// to an operator ("the sitemap is rebuilt daily"), and a rebuild also happens
// on the next request after the window — which is when anybody would notice.
func (s settings) rebuildEvery() time.Duration {
	switch strings.ToLower(strings.TrimSpace(s.frequency)) {
	case "hourly":
		return time.Hour
	case "twice-daily":
		return 12 * time.Hour
	default:
		// `daily`, unset, and anything unknown: an unrecognised value keeps the
		// default rather than disabling the window altogether, which would
		// rebuild on every request.
		return 24 * time.Hour
	}
}

// settingFields declares the settings the plugin reads.
//
// The types are the admin application's own vocabulary (`bool`, `number`,
// `select`), and every default is the value [readSettings] falls back to — the
// form and the server must agree, or the operator sees one value and the forum
// uses another.
func settingFields() []plugin.SettingField {
	return []plugin.SettingField{
		{
			Key:     SettingMode,
			Label:   "Sitemap generation mode",
			Type:    "select",
			Default: modeRun,
			Options: []string{modeRun, modeMultiFile},
		},
		{
			Key:     SettingFrequency,
			Label:   "Cached sitemap rebuild frequency",
			Type:    "select",
			Default: defaultFrequency,
			Options: []string{"hourly", "twice-daily", "daily"},
		},
		{
			Key:     SettingExcludeUsers,
			Label:   "Exclude user profiles from the sitemap",
			Type:    "bool",
			Default: "0",
		},
		{
			Key:     SettingExcludeTags,
			Label:   "Exclude tag pages from the sitemap",
			Type:    "bool",
			Default: "0",
		},
		{
			Key:     SettingUserThreshold,
			Label:   "Minimum comments before a user profile is listed",
			Type:    "number",
			Default: "5",
		},
		{
			Key:     SettingTagThreshold,
			Label:   "Minimum discussions before a tag page is listed",
			Type:    "number",
			Default: "5",
		},
		{
			Key:     SettingIncludePriority,
			Label:   "Include <priority> in the sitemap",
			Type:    "bool",
			Default: "0",
		},
		{
			Key:     SettingIncludeChangeFreq,
			Label:   "Include <changefreq> in the sitemap",
			Type:    "bool",
			Default: "0",
		},
	}
}

// readSettings reads the operator's choices in ONE query.
//
// The settings that matter are eight, and each read through the API server's
// `SettingValue` would be its own query on a route a crawler may hit often. One
// scan of a table with tens of rows is cheaper and cannot disagree with itself
// within a build.
func readSettings(app core.App) settings {
	s := settings{
		mode:          modeRun,
		frequency:     defaultFrequency,
		userThreshold: defaultUserThreshold,
		tagThreshold:  defaultTagThreshold,
	}
	if app == nil {
		return s
	}

	collection, err := app.FindCollectionByNameOrId(settingsCollection)
	if err != nil {
		return s
	}
	records, err := app.FindAllRecords(collection)
	if err != nil {
		return s
	}

	for _, record := range records {
		value := record.Get("value")
		switch record.GetString("key") {
		case SettingMode:
			s.mode = textOr(value, s.mode)
		case SettingFrequency:
			s.frequency = textOr(value, s.frequency)
		case SettingExcludeUsers:
			s.excludeUsers = boolOr(value, s.excludeUsers)
		case SettingExcludeTags:
			s.excludeTags = boolOr(value, s.excludeTags)
		case SettingUserThreshold:
			s.userThreshold = thresholdOr(value, s.userThreshold)
		case SettingTagThreshold:
			s.tagThreshold = thresholdOr(value, s.tagThreshold)
		case SettingIncludePriority:
			s.includePriority = boolOr(value, s.includePriority)
		case SettingIncludeChangeFreq:
			s.includeChangeFreq = boolOr(value, s.includeChangeFreq)
		default:
			// Another plugin's setting, or one this build does not know.
		}
	}

	return s
}

// textOr reads a string setting, falling back when it is unset or blank.
func textOr(value any, fallback string) string {
	text, ok := api.SettingString(value)
	if !ok {
		return fallback
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return fallback
	}
	return text
}

// boolOr reads a boolean setting.
//
// The shared reader handles every shape the settings column can arrive in
// (`types.JSONRaw`, a string, a bool), which is the trap that made the
// gamification settings read as "off" whatever was stored.
func boolOr(value any, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return api.SettingTruthy(value, fallback)
}

// thresholdOr reads a non-negative integer setting.
func thresholdOr(value any, fallback int) int {
	text, ok := api.SettingString(value)
	if !ok {
		return fallback
	}
	number, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil || number < 0 {
		return fallback
	}
	return number
}
