package inkos

import (
	"encoding/json"
	"strings"
	"sync"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/llm"
)

// The module's settings row.
const (
	// settingsCollection holds the module's configuration.
	settingsCollection = "inkos_settings"
	// settingsRecordKey is the row the module reads and writes.
	settingsRecordKey = "PROVIDERS"
	// settingsStoreKey namespaces the per-app cache on `app.Store()`.
	settingsStoreKey = "riff.inkos.settings"
)

// ProviderSetting is one endpoint, as an operator configures it.
//
// The API key is write-only: a read never returns it, and a write that omits it
// keeps the stored one — the same rule the instance settings follow, and for the
// same reason. A client that reads the settings and saves them back would
// otherwise CLEAR the credential on every save.
type ProviderSetting struct {
	// Name is the key a stage refers to.
	Name string `json:"name"`
	// BaseURL is the API root.
	BaseURL string `json:"base_url"`
	// APIKey is the bearer credential. It is never returned by a read.
	APIKey string `json:"api_key,omitempty"`
	// APIKeySet tells a client whether a key is stored.
	APIKeySet bool `json:"api_key_set"`
	// RequestsPerMinute throttles this provider. Zero means unthrottled.
	RequestsPerMinute int `json:"requests_per_minute,omitempty"`
	// FailureThreshold is how many consecutive failures quarantine it.
	FailureThreshold int `json:"failure_threshold,omitempty"`
}

// StageSetting assigns a model to one pipeline stage.
type StageSetting struct {
	// Provider names a ProviderSetting.
	Provider string `json:"provider"`
	// Model is the model name.
	Model string `json:"model"`
	// Stream turns on SSE streaming.
	Stream bool `json:"stream,omitempty"`
	// Temperature and MaxTokens override the provider defaults.
	Temperature *float64 `json:"temperature,omitempty"`
	MaxTokens   int      `json:"max_tokens,omitempty"`
}

// Settings is the module's stored configuration.
type Settings struct {
	// Providers are the endpoints a stage may route to.
	Providers []ProviderSetting `json:"providers"`
	// Stages assigns a model to each stage. `default` is the fallback for a stage
	// with no entry.
	Stages map[string]StageSetting `json:"stages"`
	// MaxRevisionRounds bounds the audit→revise cycle. Zero means one.
	MaxRevisionRounds int `json:"max_revision_rounds,omitempty"`
}

// settingsCache is the per-app settings cache.
//
// The settings are read on EVERY chapter run — the runner resolves a client per
// stage — and a row that changes maybe once a month does not justify a query per
// run. The cache is invalidated by a RECORD HOOK, not a TTL, for the reason
// pb/connect's identity cache documents: a TTL serves a stale value for up to its
// window, and an operator who changes a model expects the change to apply to the
// next run.
type settingsCache struct {
	mu       sync.Mutex
	loaded   bool
	settings Settings
}

// settingsFor returns the app's cache, creating it on first use.
func settingsFor(app core.App) *settingsCache {
	raw := app.Store().GetOrSet(settingsStoreKey, func() any { return &settingsCache{} })
	cache, ok := raw.(*settingsCache)
	if !ok {
		// Another component claimed the key. Hand back a throwaway cache: the
		// caller still gets correct settings, it just does not share them.
		return &settingsCache{}
	}

	return cache
}

// LoadSettings returns the instance's settings, reading the row on a cache miss.
//
// A MISSING ROW IS THE DEFAULTS, not an error: a fresh instance has no settings,
// and an instance with no model configured is a legitimate state — its books are
// still readable and exportable, and only a chapter WRITE is refused.
func LoadSettings(app core.App) Settings {
	cache := settingsFor(app)

	cache.mu.Lock()
	defer cache.mu.Unlock()

	if cache.loaded {
		return cache.settings
	}

	cache.settings = readSettingsRow(app)
	cache.loaded = true

	return cache.settings
}

// readSettingsRow reads the settings row directly.
//
// An unreadable payload yields the defaults rather than an error: a corrupted row
// must not make the module unbootable, and an operator can re-save the settings.
func readSettingsRow(app core.App) Settings {
	record, err := app.FindFirstRecordByFilter(
		settingsCollection,
		"key = {:key}",
		map[string]any{"key": settingsRecordKey},
	)
	if err != nil || record == nil {
		return Settings{}
	}

	var settings Settings
	if err := json.Unmarshal([]byte(record.GetString("payload")), &settings); err != nil {
		return Settings{}
	}

	return settings
}

// InvalidateSettings drops the cached settings, so the next read reloads them.
//
// It is called from a record hook on the collection — not from the handler —
// because a migration, a script, a direct edit and the module's own route all
// write the row, and only a record hook sees all of them.
func InvalidateSettings(app core.App) {
	cache := settingsFor(app)

	cache.mu.Lock()
	cache.loaded = false
	cache.mu.Unlock()
}

// installSettingsInvalidation wires the cache to the settings row.
func installSettingsInvalidation(app core.App) {
	invalidate := func(e *core.RecordEvent) error {
		InvalidateSettings(e.App)
		return e.Next()
	}

	app.OnRecordAfterCreateSuccess(settingsCollection).BindFunc(invalidate)
	app.OnRecordAfterUpdateSuccess(settingsCollection).BindFunc(invalidate)
	app.OnRecordAfterDeleteSuccess(settingsCollection).BindFunc(invalidate)
}

// SaveSettings stores the settings and drops the cache.
//
// # THE STORED KEY IS PRESERVED WHEN THE REQUEST OMITS IT
//
// The key is write-only, so a client that read the settings and saves them back
// sends an EMPTY key — because that is what it was given. Writing that payload
// verbatim would CLEAR the credential, and the next chapter would fail with an
// auth error the author never sees.
//
// So an empty key on a provider that already has one KEEPS the stored key. A
// provider with no stored key keeps the empty one, which is "no key needed" — the
// same rule the instance's SMTP password follows.
func SaveSettings(app core.App, settings Settings) error {
	stored := readSettingsRow(app)
	storedKeys := make(map[string]string, len(stored.Providers))
	for _, provider := range stored.Providers {
		if provider.APIKey != "" {
			storedKeys[provider.Name] = provider.APIKey
		}
	}

	for index := range settings.Providers {
		if settings.Providers[index].APIKey == "" {
			if key, found := storedKeys[settings.Providers[index].Name]; found {
				settings.Providers[index].APIKey = key
			}
		}
	}

	collection, err := app.FindCachedCollectionByNameOrId(settingsCollection)
	if err != nil {
		return pkgerrors.Wrap(err, "inkos: the settings collection is missing")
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

	payload, err := json.Marshal(settings)
	if err != nil {
		return pkgerrors.Wrap(err, "inkos: could not encode the settings")
	}

	record.Set("payload", string(payload))

	if err := app.Save(record); err != nil {
		return pkgerrors.Wrap(err, "inkos: could not save the settings")
	}

	InvalidateSettings(app)

	return nil
}

// PublicSettings returns the settings with every API key removed and the
// `api_key_set` companion filled in.
//
// This is the SHAPE a client sees. A caller that is allowed to write a new key
// still sends one; a caller that only reads never receives one.
func PublicSettings(settings Settings) Settings {
	public := Settings{
		Providers:         make([]ProviderSetting, len(settings.Providers)),
		Stages:            settings.Stages,
		MaxRevisionRounds: settings.MaxRevisionRounds,
	}

	for index, provider := range settings.Providers {
		provider.APIKeySet = provider.APIKey != ""
		provider.APIKey = ""
		public.Providers[index] = provider
	}

	return public
}

// RouterConfig renders the stored settings as the router's own configuration.
func (s Settings) RouterConfig() ([]llm.ProviderConfig, map[string]llm.StageConfig) {
	providers := make([]llm.ProviderConfig, 0, len(s.Providers))
	for _, provider := range s.Providers {
		if strings.TrimSpace(provider.Name) == "" || strings.TrimSpace(provider.BaseURL) == "" {
			continue
		}

		providers = append(providers, llm.ProviderConfig{
			Name:              provider.Name,
			BaseURL:           provider.BaseURL,
			APIKey:            provider.APIKey,
			RequestsPerMinute: provider.RequestsPerMinute,
			FailureThreshold:  provider.FailureThreshold,
		})
	}

	stages := make(map[string]llm.StageConfig, len(s.Stages))
	for stage, config := range s.Stages {
		stages[stage] = llm.StageConfig{
			Provider:    config.Provider,
			Model:       config.Model,
			Stream:      config.Stream,
			Temperature: config.Temperature,
			MaxTokens:   config.MaxTokens,
		}
	}

	return providers, stages
}
