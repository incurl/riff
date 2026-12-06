package miniflux

import (
	"database/sql"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Settings is the module's central configuration.
//
// # Where it lives
//
// Upstream reads 4,500 lines of environment variables through its own parser.
// Here the settings are a row in PocketBase's `instance_settings` collection,
// under the `MINIFLUX` key — the same store the instance's `GENERAL`, `STORAGE`
// and `AI` settings already use — so an operator edits them from the admin
// panel and they survive a restart with the rest of the instance's state.
//
// Environment variables are NOT the source of truth. A deployment may seed the
// defaults (`RIFF_MINIFLUX_*`), but the stored row wins, because an operator who
// changes a setting in the panel and finds the process still using the
// environment variable has a setting that does not work.
//
// # Why it is read through app.Store()
//
// Requirement: reuse PocketBase's own per-app store rather than adding a cache
// layer. The settings are read on EVERY feed poll — the timeout, the body
// ceiling, the user agent — and a poll happens on a background worker for every
// feed on its own schedule. Reading the row each time would be a query per poll
// for a value that changes maybe once a month.
//
// The cache is INVALIDATED BY A RECORD HOOK on `instance_settings`, not by a
// TTL, for the reason pb/connect's identity cache documents: a TTL serves a
// stale value for up to its window, and an operator who raises a ceiling
// expects the raise to apply to the next poll. The hook drops the entry the
// moment the row is written, so the only stale window is sub-millisecond.
const settingsStoreKey = "riff.miniflux.settings"

// settingsRecordKey is the `instance_settings` row the module reads.
const settingsRecordKey = "MINIFLUX"

// settingsCollection is the instance's shared settings table.
const settingsCollection = "instance_settings"

// The field names of the stored JSON payload.
//
// They are the wire names the admin form posts, so a rename is a breaking change
// for a form that was already filled in — which is why they are constants.
const (
	fieldFetchEnabled          = "fetch_enabled"
	fieldFetchTimeoutSeconds   = "fetch_timeout_seconds"
	fieldMaxBodySizeMB         = "max_body_size_mb"
	fieldUserAgent             = "user_agent"
	fieldProxyURL              = "proxy_url"
	fieldPollingScheduler      = "polling_scheduler"
	fieldRoundRobinMin         = "round_robin_min_minutes"
	fieldRoundRobinMax         = "round_robin_max_minutes"
	fieldEntryFrequencyMin     = "entry_frequency_min_minutes"
	fieldEntryFrequencyMax     = "entry_frequency_max_minutes"
	fieldEntryFrequencyFactor  = "entry_frequency_factor"
	fieldErrorLimit            = "polling_error_limit"
	fieldBatchSize             = "batch_size"
	fieldAllowPrivateNetworks  = "allow_private_networks"
	fieldAllowPrivateFeedProxy = "allow_private_feed_proxy"
	fieldYouTubeEmbedDomain    = "youtube_embed_domain"
	fieldInvidiousInstance     = "invidious_instance"
	fieldYouTubeEmbedOverride  = "youtube_embed_url_override"
	fieldRSSBridgeEnabled      = "rssbridge_enabled"
	fieldRSSBridgeURL          = "rssbridge_url"
	fieldRSSBridgeToken        = "rssbridge_token"
)

// Upstream's installed defaults, which a fresh instance gets.
const (
	defaultFetchTimeoutSeconds  = 20
	defaultMaxBodySizeMB        = 10
	defaultRoundRobinMin        = 60
	defaultRoundRobinMax        = 1440
	defaultEntryFrequencyMin    = 60
	defaultEntryFrequencyMax    = 1440
	defaultEntryFrequencyFactor = 1
	// defaultErrorLimit is upstream's `POLLING_PARSING_ERROR_LIMIT`: a feed that
	// has failed this many times is SKIPPED by the scheduler rather than polled
	// again. It is the mechanism that keeps a dead feed from occupying a worker
	// on every tick, and upstream's default is 0 — no limit, so nothing is
	// skipped until an operator asks for it.
	defaultErrorLimit = 0
	// defaultBatchSize is how many due feeds one scheduler tick enqueues.
	defaultBatchSize = 100
	// defaultUserAgent mirrors upstream's, which is what a publisher's rate
	// limiter and its "who is this?" log expect to see.
	defaultUserAgent = "Mozilla/5.0 (compatible; Miniflux; +https://miniflux.app)"

	// The sanitizer's defaults, shared with the sanitizer package so the two
	// cannot disagree about what an unset setting means.
	defaultYouTubeEmbedDomain   = "www.youtube-nocookie.com"
	defaultInvidiousInstance    = "yewtu.be"
	defaultYouTubeEmbedOverride = "https://www.youtube-nocookie.com/embed/"
)

// Settings is the module's configuration as the refresh path consumes it.
//
// The values are ALREADY RESOLVED: a default has been applied, a duration is a
// time.Duration, a URL is a *url.URL. A caller therefore never has to know what
// an unset field means, which is where an unset field usually goes wrong.
type Settings struct {
	// FetchEnabled turns the whole poller off. It is the operator's switch for
	// "stop hitting the network", and it is checked by the scheduler rather than
	// by each worker so no task is enqueued at all.
	FetchEnabled bool

	// FetchTimeout bounds one HTTP request.
	FetchTimeout time.Duration
	// MaxBodySizeMB bounds a fetched document, in MiB.
	MaxBodySizeMB int64
	// UserAgent is the default User-Agent, used when a feed sets none.
	UserAgent string
	// ProxyURL is the instance-wide proxy.
	ProxyURL *url.URL

	// PollingPeriod is the scheduler's minimum interval: how often the CRON
	// SCAN runs. It is separate from the per-feed interval below, because a
	// scan that runs every minute over feeds due hourly is cheap, while polling
	// every feed every minute is not.
	PollingPeriod time.Duration

	// The scheduler and its bounds.
	Scheduler            string
	RoundRobinMin        time.Duration
	RoundRobinMax        time.Duration
	EntryFrequencyMin    time.Duration
	EntryFrequencyMax    time.Duration
	EntryFrequencyFactor int

	// ErrorLimit is how many consecutive failures a feed may accumulate before
	// the scheduler stops selecting it. Zero means no limit.
	ErrorLimit int
	// BatchSize is how many due feeds one tick enqueues.
	BatchSize int

	// AllowPrivateNetworks and AllowPrivateFeedProxy are the SSRF guards.
	// Both default FALSE — see handler.Options, where the consequence of
	// turning them on is spelled out.
	AllowPrivateNetworks  bool
	AllowPrivateFeedProxy bool

	// The sanitizer's operator settings.
	YouTubeEmbedDomain      string
	InvidiousInstance       string
	YouTubeEmbedURLOverride string

	// The RSS-Bridge instance, used by feed DISCOVERY (upstream's step 6).
	//
	// # Why this is an instance setting, where upstream keeps it per user
	//
	// Upstream stores the bridge URL and token on the user's integrations row,
	// edited from `/integrations`. That page's other 30 sections are the delivery
	// integrations this port does not have, so the page is not served — and a
	// setting with no form is a setting nobody can change. Putting the bridge
	// here means one bridge per INSTANCE, configured where every other setting
	// lives, which is also how an operator would deploy it.
	//
	// The token is a credential. It is stored like the SMTP password and never
	// logged: rssbridge redacts the request URL before it logs it.
	RSSBridgeEnabled bool
	RSSBridgeURL     string
	RSSBridgeToken   string

	// InstanceURL is the instance's public origin, used where a page needs an
	// ABSOLUTE URL. It comes from the deployment (RIFF_INSTANCE_URL) rather than
	// from this settings row: it is a property of where the process runs, not a
	// preference, and a wrong value in a form would break every shared link.
	InstanceURL string

	// The media proxy's settings. The mode is upstream's `MEDIA_PROXY_MODE`:
	// `none`, `http-only` or `all`.
	MediaProxyMode string
	// MediaProxyResourceTypes are the kinds to rewrite: image, audio, video.
	MediaProxyResourceTypes []string
}

// DefaultSettings returns upstream's installed defaults.
//
// FetchEnabled is TRUE, which is upstream's behaviour: a feed reader whose
// poller starts off would look broken on a fresh install, and the operator who
// wants it off can turn it off.
func DefaultSettings() Settings {
	return Settings{
		FetchEnabled: true,

		FetchTimeout:  defaultFetchTimeoutSeconds * time.Second,
		MaxBodySizeMB: defaultMaxBodySizeMB,
		UserAgent:     defaultUserAgent,

		PollingPeriod: time.Minute,

		Scheduler:            model.SchedulerRoundRobin,
		RoundRobinMin:        defaultRoundRobinMin * time.Minute,
		RoundRobinMax:        defaultRoundRobinMax * time.Minute,
		EntryFrequencyMin:    defaultEntryFrequencyMin * time.Minute,
		EntryFrequencyMax:    defaultEntryFrequencyMax * time.Minute,
		EntryFrequencyFactor: defaultEntryFrequencyFactor,

		ErrorLimit: defaultErrorLimit,
		BatchSize:  defaultBatchSize,

		// The media proxy is OFF by default, which is upstream's default: proxying
		// every image through the instance is a bandwidth decision an operator makes
		// deliberately, not one a fresh install should make for them.
		MediaProxyMode:          "none",
		MediaProxyResourceTypes: []string{"image"},

		YouTubeEmbedDomain:      defaultYouTubeEmbedDomain,
		InvidiousInstance:       defaultInvidiousInstance,
		YouTubeEmbedURLOverride: defaultYouTubeEmbedOverride,
	}
}

// MaxBodyBytes returns the body ceiling in bytes.
func (s Settings) MaxBodyBytes() int64 {
	return s.MaxBodySizeMB * 1024 * 1024
}

// PollingOptions projects the settings onto the model's scheduling value.
//
// The projection exists so `model.Feed.ScheduleNextCheck` stays free of the
// settings shape: the model declares what a schedule needs, and this is the one
// place that knows how an operator's settings fill it.
func (s Settings) PollingOptions() model.PollingOptions {
	return model.PollingOptions{
		Scheduler:                 s.Scheduler,
		RoundRobinMinInterval:     s.RoundRobinMin,
		RoundRobinMaxInterval:     s.RoundRobinMax,
		EntryFrequencyMinInterval: s.EntryFrequencyMin,
		EntryFrequencyMaxInterval: s.EntryFrequencyMax,
		EntryFrequencyFactor:      s.EntryFrequencyFactor,
	}
}

// settingsCache is the per-app cached settings.
type settingsCache struct {
	mu sync.RWMutex
	// value is the resolved settings; loaded reports whether it has been.
	value  Settings
	loaded bool
}

// settingsFor returns the app's settings cache, creating it on first use.
//
// GetOrSet is atomic (it re-checks under the write lock), so two concurrent
// callers share one cache, and the key is per app so the many apps a test binary
// boots cannot see each other's settings.
func settingsFor(app core.App) *settingsCache {
	raw := app.Store().GetOrSet(settingsStoreKey, func() any { return &settingsCache{} })
	cache, ok := raw.(*settingsCache)
	if !ok {
		// Another component claimed the key. Rather than panic, hand back a
		// throwaway cache: the caller still gets correct settings, it just does
		// not share them.
		return &settingsCache{}
	}
	return cache
}

// LoadSettings returns the instance's settings, reading the row on a cache miss.
//
// A MISSING ROW IS THE DEFAULTS, not an error: a fresh instance has no settings
// row until an operator saves one, and a poller that refused to run until then
// would be a feed reader that does nothing on first boot.
func LoadSettings(app core.App) (Settings, error) {
	cache := settingsFor(app)

	cache.mu.RLock()
	value, loaded := cache.value, cache.loaded
	cache.mu.RUnlock()
	if loaded {
		return value, nil
	}

	settings, err := readSettings(app)
	if err != nil {
		return Settings{}, err
	}

	cache.mu.Lock()
	cache.value, cache.loaded = settings, true
	cache.mu.Unlock()

	return settings, nil
}

// readSettings reads and resolves the settings row.
func readSettings(app core.App) (Settings, error) {
	settings := DefaultSettings()

	record, err := app.FindFirstRecordByFilter(
		settingsCollection,
		"key = {:key}",
		map[string]any{"key": settingsRecordKey},
	)
	if err != nil {
		// NO ROW is the defaults: a fresh instance has none until an operator
		// saves one, and a poller that refused to run until then would be a
		// feed reader that does nothing on first boot.
		//
		// Any OTHER error is a real failure and is returned: treating a broken
		// database as "no settings" would silently poll with defaults the
		// operator never chose, on an instance whose settings they had set —
		// which is a wrong behaviour that looks like a working one.
		if errors.Is(err, sql.ErrNoRows) {
			return settings, nil
		}
		return Settings{}, errors.Wrap(err, "miniflux: could not read the settings row")
	}

	// The payload is a JSON field, so it arrives as raw bytes rather than a
	// map — the trap the forum's settings reader documents. Every shape the
	// column can take is accepted, and a malformed payload falls back to the
	// defaults rather than refusing to poll.
	payload := decodeSettingsPayload(record)
	if payload == nil {
		return settings, nil
	}

	applySettingsPayload(&settings, payload)
	return settings, nil
}

// decodeSettingsPayload reads the stored JSON object.
func decodeSettingsPayload(record *core.Record) map[string]any {
	raw := record.Get("payload")
	if raw == nil {
		return nil
	}
	decoded, err := decodeJSONObject(raw)
	if err != nil {
		return nil
	}
	return decoded
}

// applySettingsPayload overlays the stored values onto the resolved defaults.
//
// A value that does not parse is IGNORED rather than fatal: an operator who
// typed into a number field and got "abc" saved should not stop the poller, and
// the default for that one field is what they had before.
func applySettingsPayload(settings *Settings, payload map[string]any) {
	if value, ok := boolValue(payload[fieldFetchEnabled]); ok {
		settings.FetchEnabled = value
	}
	if value, ok := intValue(payload[fieldFetchTimeoutSeconds]); ok && value > 0 {
		settings.FetchTimeout = time.Duration(value) * time.Second
	}
	if value, ok := intValue(payload[fieldMaxBodySizeMB]); ok && value > 0 {
		settings.MaxBodySizeMB = int64(value)
	}
	if value, ok := stringValue(payload[fieldUserAgent]); ok && value != "" {
		settings.UserAgent = value
	}
	// An empty proxy means NO proxy, so it is applied rather than skipped: an
	// operator who clears the field expects the instance to stop using it.
	if value, ok := stringValue(payload[fieldProxyURL]); ok {
		settings.ProxyURL = parseProxyURL(value)
	}

	if value, ok := stringValue(payload[fieldPollingScheduler]); ok {
		switch value {
		case model.SchedulerEntryFrequency, model.SchedulerRoundRobin:
			settings.Scheduler = value
		default:
			// An unrecognised scheduler keeps round-robin rather than leaving the
			// stored typo in place: a feed polled on a rule nobody chose is worse
			// than a feed polled on the documented default.
			settings.Scheduler = model.SchedulerRoundRobin
		}
	}
	if value, ok := intValue(payload[fieldRoundRobinMin]); ok && value > 0 {
		settings.RoundRobinMin = time.Duration(value) * time.Minute
	}
	if value, ok := intValue(payload[fieldRoundRobinMax]); ok && value > 0 {
		settings.RoundRobinMax = time.Duration(value) * time.Minute
	}
	if value, ok := intValue(payload[fieldEntryFrequencyMin]); ok && value > 0 {
		settings.EntryFrequencyMin = time.Duration(value) * time.Minute
	}
	if value, ok := intValue(payload[fieldEntryFrequencyMax]); ok && value > 0 {
		settings.EntryFrequencyMax = time.Duration(value) * time.Minute
	}
	if value, ok := intValue(payload[fieldEntryFrequencyFactor]); ok && value > 0 {
		settings.EntryFrequencyFactor = value
	}

	if value, ok := intValue(payload[fieldErrorLimit]); ok && value >= 0 {
		settings.ErrorLimit = value
	}
	if value, ok := intValue(payload[fieldBatchSize]); ok && value > 0 {
		settings.BatchSize = value
	}

	if value, ok := boolValue(payload[fieldAllowPrivateNetworks]); ok {
		settings.AllowPrivateNetworks = value
	}
	if value, ok := boolValue(payload[fieldAllowPrivateFeedProxy]); ok {
		settings.AllowPrivateFeedProxy = value
	}

	if value, ok := stringValue(payload[fieldYouTubeEmbedDomain]); ok {
		settings.YouTubeEmbedDomain = value
	}
	if value, ok := stringValue(payload[fieldInvidiousInstance]); ok {
		settings.InvidiousInstance = value
	}
	if value, ok := stringValue(payload[fieldYouTubeEmbedOverride]); ok {
		settings.YouTubeEmbedURLOverride = value
	}

	if value, ok := boolValue(payload[fieldRSSBridgeEnabled]); ok {
		settings.RSSBridgeEnabled = value
	}
	if value, ok := stringValue(payload[fieldRSSBridgeURL]); ok {
		settings.RSSBridgeURL = value
	}
	if value, ok := stringValue(payload[fieldRSSBridgeToken]); ok {
		settings.RSSBridgeToken = value
	}
}

// parseProxyURL parses a proxy URL, returning nil for an empty or invalid one.
//
// An invalid proxy is treated as NO proxy rather than as an error: a poller that
// refused to start because of a typo in a proxy field would be a poller that
// looks broken, while falling back to a direct fetch is what the operator had
// before they typed it.
func parseProxyURL(value string) *url.URL {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return nil
	}
	return parsed
}

// InvalidateSettings drops the cached settings, so the next read reloads them.
//
// It is called from a record hook on `instance_settings`, which is what makes an
// operator's save take effect on the next poll rather than on the next restart.
func InvalidateSettings(app core.App) {
	cache := settingsFor(app)
	cache.mu.Lock()
	cache.loaded = false
	cache.mu.Unlock()
}

// installSettingsInvalidation wires the cache to the settings row.
//
// The hook is on the RECORD, not on the admin route: a migration, a script, a
// direct edit and the admin panel all write the row and none of them goes through
// one handler. Binding it to the record is what makes every path invalidate.
func installSettingsInvalidation(app core.App) {
	invalidate := func(e *core.RecordEvent) error {
		InvalidateSettings(app)
		return e.Next()
	}
	app.OnRecordAfterCreateSuccess(settingsCollection).BindFunc(invalidate)
	app.OnRecordAfterUpdateSuccess(settingsCollection).BindFunc(invalidate)
	app.OnRecordAfterDeleteSuccess(settingsCollection).BindFunc(invalidate)
}

// SaveSettings stores the module's settings.
//
// It writes the `instance_settings` row and drops the cache, so the caller's next
// read sees what it just saved without waiting for a hook. The row is created on
// first save, because a fresh instance has none.
func SaveSettings(app core.App, settings Settings) error {
	collection, err := app.FindCachedCollectionByNameOrId(settingsCollection)
	if err != nil {
		return errors.Wrap(err, "miniflux: the instance_settings collection is missing")
	}

	record, err := app.FindFirstRecordByFilter(
		settingsCollection,
		"key = {:key}",
		map[string]any{"key": settingsRecordKey},
	)
	if err != nil {
		record = core.NewRecord(collection)
		record.Set("key", settingsRecordKey)
	}

	record.Set("payload", settingsPayload(settings))

	if err := app.Save(record); err != nil {
		return errors.Wrap(err, "miniflux: could not save the settings")
	}

	InvalidateSettings(app)
	return nil
}

// settingsPayload renders the settings as the stored JSON object.
//
// Every field is written, including the ones at their default: a stored payload
// that omitted a default would make "the operator chose the default" and "the
// operator never touched it" indistinguishable, and the admin form cannot show a
// field's current value without it.
func settingsPayload(settings Settings) map[string]any {
	payload := map[string]any{
		fieldFetchEnabled:          settings.FetchEnabled,
		fieldFetchTimeoutSeconds:   int(settings.FetchTimeout / time.Second),
		fieldMaxBodySizeMB:         int(settings.MaxBodySizeMB),
		fieldUserAgent:             settings.UserAgent,
		fieldProxyURL:              proxyURLString(settings.ProxyURL),
		fieldPollingScheduler:      settings.Scheduler,
		fieldRoundRobinMin:         int(settings.RoundRobinMin / time.Minute),
		fieldRoundRobinMax:         int(settings.RoundRobinMax / time.Minute),
		fieldEntryFrequencyMin:     int(settings.EntryFrequencyMin / time.Minute),
		fieldEntryFrequencyMax:     int(settings.EntryFrequencyMax / time.Minute),
		fieldEntryFrequencyFactor:  settings.EntryFrequencyFactor,
		fieldErrorLimit:            settings.ErrorLimit,
		fieldBatchSize:             settings.BatchSize,
		fieldAllowPrivateNetworks:  settings.AllowPrivateNetworks,
		fieldAllowPrivateFeedProxy: settings.AllowPrivateFeedProxy,
		fieldYouTubeEmbedDomain:    settings.YouTubeEmbedDomain,
		fieldInvidiousInstance:     settings.InvidiousInstance,
		fieldYouTubeEmbedOverride:  settings.YouTubeEmbedURLOverride,
		fieldRSSBridgeEnabled:      settings.RSSBridgeEnabled,
		fieldRSSBridgeURL:          settings.RSSBridgeURL,
		fieldRSSBridgeToken:        settings.RSSBridgeToken,
	}
	return payload
}

// proxyURLString renders a proxy URL, or the empty string for none.
func proxyURLString(proxyURL *url.URL) string {
	if proxyURL == nil {
		return ""
	}
	return proxyURL.String()
}

// ---------------------------------------------------------------------------
// Value readers
//
// The stored payload arrives as a decoded JSON object, whose numbers are
// float64. Each reader accepts every shape the value can plausibly take — a
// JSON number, a string a form posted, a bool — and reports whether it could,
// so an unparseable value is skipped rather than coerced to zero. Coercing is
// how a body ceiling becomes 0, and a ceiling of 0 is not "unlimited" here.
// ---------------------------------------------------------------------------

// boolValue reads a boolean from a JSON value.
func boolValue(value any) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(typed))
		if err != nil {
			return false, false
		}
		return parsed, true
	case float64:
		return typed != 0, true
	default:
		return false, false
	}
}

// intValue reads an integer from a JSON value.
func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0, false
		}
		return parsed, true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// stringValue reads a string from a JSON value.
func stringValue(value any) (string, bool) {
	typed, ok := value.(string)
	if !ok {
		return "", false
	}
	return typed, true
}
