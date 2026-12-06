package miniflux

import (
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The settings: the defaults, the round trip, and the cache's invalidation.

// TestSettings_FreshInstanceGetsTheDefaults pins that a missing row is the
// defaults rather than an error.
//
// A fresh instance has no settings row until an operator saves one, and a poller
// that refused to run until then would be a feed reader that does nothing on
// first boot.
func TestSettings_FreshInstanceGetsTheDefaults(t *testing.T) {
	app := newTestApp(t)

	settings, err := LoadSettings(app)
	require.NoError(t, err)

	assert.True(t, settings.FetchEnabled, "the poller starts ON, as upstream's does")
	assert.Equal(t, 20*time.Second, settings.FetchTimeout)
	assert.Equal(t, int64(10), settings.MaxBodySizeMB)
	assert.Equal(t, int64(10*1024*1024), settings.MaxBodyBytes())
	assert.Equal(t, defaultUserAgent, settings.UserAgent)
	assert.Nil(t, settings.ProxyURL)

	assert.Equal(t, "round_robin", settings.Scheduler)
	assert.Equal(t, 60*time.Minute, settings.RoundRobinMin)
	assert.Equal(t, 1440*time.Minute, settings.RoundRobinMax)
	assert.Equal(t, 0, settings.ErrorLimit, "upstream's default limit is 0: no feed is skipped")
	assert.Equal(t, 100, settings.BatchSize)

	// The SSRF guards default OFF, which is the safe default.
	assert.False(t, settings.AllowPrivateNetworks)
	assert.False(t, settings.AllowPrivateFeedProxy)
}

// TestSettings_RoundTrip pins that a save is what the next load returns.
//
// This is the test that catches the JSON-column trap: a reader that only handles
// a map (or only raw bytes) reads the other shape as EMPTY, so the save looks
// fine and the value never comes back.
func TestSettings_RoundTrip(t *testing.T) {
	app := newTestApp(t)

	original := DefaultSettings()
	original.FetchEnabled = false
	original.FetchTimeout = 45 * time.Second
	original.MaxBodySizeMB = 25
	original.UserAgent = "Custom/1.0"
	original.ProxyURL = parseProxyURL("http://proxy.example:3128")
	original.Scheduler = "entry_frequency"
	original.RoundRobinMin = 30 * time.Minute
	original.RoundRobinMax = 720 * time.Minute
	original.EntryFrequencyMin = 15 * time.Minute
	original.EntryFrequencyMax = 360 * time.Minute
	original.EntryFrequencyFactor = 3
	original.ErrorLimit = 7
	original.BatchSize = 250
	original.AllowPrivateNetworks = true
	original.AllowPrivateFeedProxy = true
	original.YouTubeEmbedDomain = "yt.example"
	original.InvidiousInstance = "invidious.example"
	original.YouTubeEmbedURLOverride = "https://yt.example/embed/"
	original.RSSBridgeEnabled = true
	original.RSSBridgeURL = "http://rssbridge.example/"
	original.RSSBridgeToken = "bridge-secret"

	require.NoError(t, SaveSettings(app, original))

	read, err := LoadSettings(app)
	require.NoError(t, err)

	assert.False(t, read.FetchEnabled)
	assert.Equal(t, 45*time.Second, read.FetchTimeout)
	assert.Equal(t, int64(25), read.MaxBodySizeMB)
	assert.Equal(t, "Custom/1.0", read.UserAgent)
	require.NotNil(t, read.ProxyURL)
	assert.Equal(t, "http://proxy.example:3128", read.ProxyURL.String())
	assert.Equal(t, "entry_frequency", read.Scheduler)
	assert.Equal(t, 30*time.Minute, read.RoundRobinMin)
	assert.Equal(t, 720*time.Minute, read.RoundRobinMax)
	assert.Equal(t, 15*time.Minute, read.EntryFrequencyMin)
	assert.Equal(t, 360*time.Minute, read.EntryFrequencyMax)
	assert.Equal(t, 3, read.EntryFrequencyFactor)
	assert.Equal(t, 7, read.ErrorLimit)
	assert.Equal(t, 250, read.BatchSize)
	assert.True(t, read.AllowPrivateNetworks)
	assert.True(t, read.AllowPrivateFeedProxy)
	assert.Equal(t, "yt.example", read.YouTubeEmbedDomain)
	assert.Equal(t, "invidious.example", read.InvidiousInstance)
	assert.Equal(t, "https://yt.example/embed/", read.YouTubeEmbedURLOverride)
	assert.True(t, read.RSSBridgeEnabled, "the bridge switch must survive a round trip")
	assert.Equal(t, "http://rssbridge.example/", read.RSSBridgeURL)
	assert.Equal(t, "bridge-secret", read.RSSBridgeToken)
}

// TestSettings_SaveSurvivesIntoAFreshLoad pins that the cache is dropped by the
// save itself, so the caller's next read sees what it just wrote.
//
// Without the invalidation, the cached defaults would be served until the
// process restarted — which is the "I saved it and nothing changed" report.
func TestSettings_SaveSurvivesIntoAFreshLoad(t *testing.T) {
	app := newTestApp(t)

	// Prime the cache with the defaults.
	first, err := LoadSettings(app)
	require.NoError(t, err)
	require.True(t, first.FetchEnabled)

	saved := DefaultSettings()
	saved.FetchEnabled = false
	require.NoError(t, SaveSettings(app, saved))

	second, err := LoadSettings(app)
	require.NoError(t, err)
	assert.False(t, second.FetchEnabled, "the save must invalidate the cache")
}

// TestSettings_AWriteThroughTheRecordAPIInvalidatesTheCache pins the HOOK.
//
// The save path drops the cache itself, but a migration, a script or a direct
// edit does not go through it — so the cache is also wired to the collection's
// record events. This writes the row directly to prove that.
func TestSettings_AWriteThroughTheRecordAPIInvalidatesTheCache(t *testing.T) {
	app := newTestApp(t)

	// Prime the cache.
	_, err := LoadSettings(app)
	require.NoError(t, err)

	// Install the invalidation hook the module installs at mount.
	installSettingsInvalidation(app)

	collection, err := app.FindCachedCollectionByNameOrId(settingsCollection)
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("key", settingsRecordKey)
	record.Set("payload", map[string]any{fieldFetchEnabled: false})
	require.NoError(t, app.Save(record))

	read, err := LoadSettings(app)
	require.NoError(t, err)
	assert.False(t, read.FetchEnabled, "a direct write must invalidate the cache")
}

// TestSettings_ABadValueIsIgnoredNotFatal pins that one unparseable field falls
// back to its default rather than stopping the poller.
func TestSettings_ABadValueIsIgnoredNotFatal(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCachedCollectionByNameOrId(settingsCollection)
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("key", settingsRecordKey)
	record.Set("payload", map[string]any{
		fieldFetchTimeoutSeconds: "not-a-number",
		fieldMaxBodySizeMB:       30,
		fieldPollingScheduler:    "not-a-scheduler",
	})
	require.NoError(t, app.Save(record))

	settings, err := LoadSettings(app)
	require.NoError(t, err)

	assert.Equal(t, 20*time.Second, settings.FetchTimeout, "a bad value keeps the default")
	assert.Equal(t, int64(30), settings.MaxBodySizeMB, "a good value beside it still applies")
	assert.Equal(t, "round_robin", settings.Scheduler, "an unknown scheduler keeps the default")
}

// TestSettings_AnUnsetSwitchIsNotAnError pins that a payload with a single key
// leaves every other setting at its default.
func TestSettings_AnUnsetSwitchIsNotAnError(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCachedCollectionByNameOrId(settingsCollection)
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("key", settingsRecordKey)
	record.Set("payload", map[string]any{fieldFetchEnabled: false})
	require.NoError(t, app.Save(record))

	settings, err := LoadSettings(app)
	require.NoError(t, err)

	assert.False(t, settings.FetchEnabled)
	assert.Equal(t, 100, settings.BatchSize, "an unmentioned setting keeps its default")
	assert.Equal(t, 20*time.Second, settings.FetchTimeout)
}

// TestSettings_TheSSRFGuardsCanBeOpened pins that the two dangerous switches
// actually work when an operator sets them — a control that cannot be turned on
// is as wrong as one that cannot be turned off.
func TestSettings_TheSSRFGuardsCanBeOpened(t *testing.T) {
	app := newTestApp(t)

	settings := DefaultSettings()
	settings.AllowPrivateNetworks = true
	settings.AllowPrivateFeedProxy = true
	require.NoError(t, SaveSettings(app, settings))

	read, err := LoadSettings(app)
	require.NoError(t, err)
	assert.True(t, read.AllowPrivateNetworks)
	assert.True(t, read.AllowPrivateFeedProxy)
}

// TestSettings_ThePollingOptionsProjection pins the projection the scheduler
// reads: a drift here is a feed polled on a schedule the operator did not set.
func TestSettings_ThePollingOptionsProjection(t *testing.T) {
	settings := DefaultSettings()
	settings.Scheduler = "entry_frequency"
	settings.RoundRobinMin = 11 * time.Minute
	settings.RoundRobinMax = 22 * time.Minute
	settings.EntryFrequencyMin = 33 * time.Minute
	settings.EntryFrequencyMax = 44 * time.Minute
	settings.EntryFrequencyFactor = 5

	polling := settings.PollingOptions()

	assert.Equal(t, "entry_frequency", polling.Scheduler)
	assert.Equal(t, 11*time.Minute, polling.RoundRobinMinInterval)
	assert.Equal(t, 22*time.Minute, polling.RoundRobinMaxInterval)
	assert.Equal(t, 33*time.Minute, polling.EntryFrequencyMinInterval)
	assert.Equal(t, 44*time.Minute, polling.EntryFrequencyMaxInterval)
	assert.Equal(t, 5, polling.EntryFrequencyFactor)
}
