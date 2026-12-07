package inkos

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/fsatomic"
)

// # The project config Studio loads before it renders anything
//
// Studio's root component fetches `GET /api/v1/project` FIRST and renders a full
// screen instead of the application when that call fails — "无法加载项目配置 /
// Failed to load project config … check that inkos.json in the project root exists
// and is valid JSON". Every page's translation helper fetches the same route again.
//
// Upstream answers it from `<projectRoot>/inkos.json`, the manifest `inkos init`
// writes, and answers `500 PROJECT_CONFIG_INVALID` when the file is missing. That is
// right for a CLI, which refuses to run outside a project, and wrong for a mounted
// module: this port has a project root whether or not anybody has created a file
// (the directory its `books/` hangs off), so the Studio showed an error no reader of
// a hosted instance could act on — and it showed it because `/project` was on the
// unported list, not because a file was missing.
//
// # Where the file lives
//
// Upstream's project root is the directory holding `works/`, `radar/` and the
// manifest. This module's equivalent is `<DataDir>/storage/inkos`, the directory its
// `books/` sits in (see Module.booksRoot), so the manifest is read from
// `<DataDir>/storage/inkos/inkos.json` — upstream's layout, one level up from the
// books. On the Fly deployment that is
// `/var/opt/riff/pb_data/storage/inkos/inkos.json`, inside the data volume.
//
// # Absent is a DEFAULT, not an error
//
// No file means the defaults `inkos init` would have written, with the model taken
// from the instance's administrator settings. Refusing to boot without a file only
// tells a reader to create one on a machine they may not control.
//
// # ... and the file is the administrator's, because it is SHARED
//
// The project root is instance-wide, so a language written here is everybody's
// language. Reads are open to any signed-in caller — they disclose the project name,
// its language and the model the instance routes through, never a book — and writes
// are administrator-only, the same split the settings surface already draws.

// projectFileName is upstream's manifest, at upstream's place inside the root.
const projectFileName = "inkos.json"

// projectDefaultStage is the settings key a stage falls back to.
const projectDefaultStage = "default"

// projectLanguages are the two the Studio UI ships a catalogue for. Upstream's
// schema is the same pair; a third value would render every label as its raw key.
var projectLanguages = map[string]bool{"zh": true, "en": true}

// projectConfig is upstream's inkos.json, in the fields this port reads.
//
// It is decoded LENIENTLY. Strictness belongs to a book's STATE, where an unknown
// field is a silently lost story rule; a project manifest is configuration that
// upstream keeps growing (`detection`, `llm.services`, `cover`, `radar`), and a key
// this port has never heard of must not stop the Studio from booting.
type projectConfig struct {
	Name     string        `json:"name"`
	Version  string        `json:"version"`
	Language string        `json:"language"`
	LLM      projectLLM    `json:"llm"`
	Notify   []any         `json:"notify"`
	Daemon   projectDaemon `json:"daemon"`
}

// projectLLM is upstream's `llm` block, in the fields the Studio displays.
type projectLLM struct {
	Provider     string   `json:"provider"`
	Service      string   `json:"service"`
	ConfigSource string   `json:"configSource"`
	BaseURL      string   `json:"baseUrl"`
	Model        string   `json:"model"`
	APIFormat    string   `json:"apiFormat"`
	Stream       bool     `json:"stream"`
	Temperature  *float64 `json:"temperature,omitempty"`
}

// projectDaemon is upstream's `daemon` block. This port runs its work on the
// instance's background queue, so the schedule is carried for compatibility and
// never consulted — an upstream CLI reading the same file still gets its timings.
type projectDaemon struct {
	Schedule struct {
		RadarCron string `json:"radarCron"`
		WriteCron string `json:"writeCron"`
	} `json:"schedule"`
	MaxConcurrentBooks int `json:"maxConcurrentBooks"`
}

// projectRoot is the directory the module's books hang off.
func (m *Module) projectRoot() string { return filepath.Dir(m.booksRoot) }

// projectConfigPath is the manifest the Studio's boot config is read from.
func (m *Module) projectConfigPath() string {
	return filepath.Join(m.projectRoot(), projectFileName)
}

// defaultProjectConfig is what `inkos init` writes, with this instance's model.
//
// The model, its provider's base URL, the stream flag and the temperature come from
// the administrator's settings, so the Studio shows the model the instance actually
// writes with rather than an empty string. `configSource` is "studio" rather than
// "env" for the same reason: the configuration lives in the application, not in the
// process environment. No API key is ever copied here — the manifest is a file an
// operator can read, and the key belongs in the settings row alone.
func (m *Module) defaultProjectConfig() projectConfig {
	settings := LoadSettings(m.app)
	stage := settings.Stages[projectDefaultStage]

	config := projectConfig{
		Name:     filepath.Base(m.projectRoot()),
		Version:  "0.1.0",
		Language: defaultLanguage,
		LLM: projectLLM{
			Provider:     stage.Provider,
			Service:      "custom",
			ConfigSource: "studio",
			APIFormat:    "chat",
			Stream:       stage.Stream,
			Model:        stage.Model,
			Temperature:  stage.Temperature,
		},
		Notify: []any{},
	}

	if strings.TrimSpace(config.LLM.Provider) == "" {
		config.LLM.Provider = "openai"
	}

	for _, provider := range settings.Providers {
		if provider.Name == stage.Provider {
			config.LLM.BaseURL = provider.BaseURL

			break
		}
	}

	config.Daemon.Schedule.RadarCron = "0 */6 * * *"
	config.Daemon.Schedule.WriteCron = "*/15 * * * *"
	config.Daemon.MaxConcurrentBooks = 3

	return config
}

// loadProjectConfig reads the manifest, falling back to the defaults.
//
// A missing file is NOT an error; a file that cannot be decoded is, because that is
// the one case where an operator has to act and the message has to name the path.
func (m *Module) loadProjectConfig() (projectConfig, error) {
	config := m.defaultProjectConfig()

	raw, err := os.ReadFile(m.projectConfigPath())
	if pkgerrors.Is(err, os.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return projectConfig{}, pkgerrors.Wrap(err, "inkos: could not read "+projectFileName)
	}

	// Decoding INTO the defaults overlays only the keys the file carries, so a
	// manifest that names just a language keeps the instance's model.
	if decodeErr := json.Unmarshal(raw, &config); decodeErr != nil {
		return projectConfig{}, pkgerrors.Wrap(decodeErr, "inkos: "+projectFileName+" is not valid JSON")
	}

	return mergeProjectDefaults(config, m.defaultProjectConfig()), nil
}

// mergeProjectDefaults fills every field the manifest left EMPTY from the instance.
//
// `inkos init` writes `"baseUrl": ""` and `"model": ""` on purpose: an empty value
// means "the Studio's own service configuration decides", which upstream then fills
// in. Decoding a file into the defaults would let those empty strings OVERWRITE a
// configured model, and the Studio would show an empty model on an instance that
// writes chapters perfectly well. Empty therefore means unset, for the same reason it
// does in upstream's loader.
func mergeProjectDefaults(config, defaults projectConfig) projectConfig {
	for _, field := range []struct {
		value    *string
		fallback string
	}{
		{&config.Name, defaults.Name},
		{&config.Version, defaults.Version},
		{&config.Language, defaults.Language},
		{&config.LLM.Provider, defaults.LLM.Provider},
		{&config.LLM.Service, defaults.LLM.Service},
		{&config.LLM.ConfigSource, defaults.LLM.ConfigSource},
		{&config.LLM.BaseURL, defaults.LLM.BaseURL},
		{&config.LLM.Model, defaults.LLM.Model},
		{&config.LLM.APIFormat, defaults.LLM.APIFormat},
	} {
		if strings.TrimSpace(*field.value) == "" {
			*field.value = field.fallback
		}
	}

	return config
}

// updateProjectDocument applies a change to the manifest, atomically.
//
// The document is re-read as a MAP and re-encoded, so every key this port does not
// model survives the write — an operator's `detection` or `llm.services` block is not
// this module's to drop. The write goes through fsatomic like every other write in
// this package, because a half-written manifest is a Studio that will not boot.
func (m *Module) updateProjectDocument(mutate func(document map[string]any) error) error {
	document := map[string]any{}

	raw, err := os.ReadFile(m.projectConfigPath())
	switch {
	case err == nil:
		if decodeErr := json.Unmarshal(raw, &document); decodeErr != nil {
			return pkgerrors.Wrap(decodeErr, projectFileName+" is not valid JSON")
		}
	case pkgerrors.Is(err, os.ErrNotExist):
		seed, seedErr := json.Marshal(m.defaultProjectConfig())
		if seedErr != nil {
			return pkgerrors.Wrap(seedErr, "could not encode the default project config")
		}
		if decodeErr := json.Unmarshal(seed, &document); decodeErr != nil {
			return pkgerrors.Wrap(decodeErr, "could not encode the default project config")
		}
	default:
		return pkgerrors.Wrap(err, "could not read "+projectFileName)
	}

	if mutateErr := mutate(document); mutateErr != nil {
		return mutateErr
	}

	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return pkgerrors.Wrap(err, "could not encode "+projectFileName)
	}

	root := m.projectRoot()
	if mkdirErr := os.MkdirAll(root, 0o750); mkdirErr != nil {
		return pkgerrors.Wrap(mkdirErr, "could not create the project root")
	}

	return fsatomic.Commit(root, []fsatomic.Write{{
		Path: projectFileName,
		Data: append(encoded, '\n'),
	}}, nil)
}

// setProjectLanguage writes the language the Studio's UI speaks.
func (m *Module) setProjectLanguage(language string) error {
	return m.updateProjectDocument(func(document map[string]any) error {
		document["language"] = language

		return nil
	})
}

// studioProjectHandler answers Studio's boot config, in upstream's shape.
//
// # Any signed-in caller, deliberately not requireOwner
//
// This is the payload the SPA fetches before it renders anything. requireOwner
// refuses a PocketBase superuser (a superuser is not a `users` record), and the
// Studio would then show the generic "failed to load project config" screen with no
// clue that the ACCOUNT, not the file, is the problem. The payload names the project,
// its language and the model — never a book.
//
// # `languageExplicit` is always true
//
// Upstream reports whether the FILE named a language so its first-run picker can
// appear. There is no per-reader project language here — the manifest is shared by
// every account — so the picker would ask a member to choose a value only an
// administrator may write. Reporting true skips it; the header's own toggle still
// offers the pair, and answers 403 for a caller who may not change it.
func (m *Module) studioProjectHandler(e *core.RequestEvent) error {
	if e.Auth == nil {
		return e.UnauthorizedError("authentication is required", nil)
	}

	config, err := m.loadProjectConfig()
	if err != nil {
		// The SPA renders this message ON its failure screen, so it is the one
		// place an operator learns which file is wrong and where it is. A bare 500
		// leaves them with the generic "check that inkos.json exists" hint.
		return e.JSON(http.StatusInternalServerError, map[string]any{
			"error":   "PROJECT_CONFIG_INVALID",
			"message": err.Error(),
			"path":    m.projectConfigPath(),
		})
	}

	return e.JSON(http.StatusOK, map[string]any{
		"name":             config.Name,
		"language":         config.Language,
		"languageExplicit": true,
		"model":            config.LLM.Model,
		"provider":         config.LLM.Provider,
		"baseUrl":          config.LLM.BaseURL,
		"stream":           config.LLM.Stream,
		"temperature":      config.LLM.Temperature,
	})
}

// studioUpdateProjectHandler merges the fields upstream's own `PUT /project`
// accepts: the language, the stream flag and the temperature.
func (m *Module) studioUpdateProjectHandler(e *core.RequestEvent) error {
	if err := requireAdministrator(e); err != nil {
		return err
	}

	var updates struct {
		Language    string   `json:"language"`
		Stream      *bool    `json:"stream"`
		Temperature *float64 `json:"temperature"`
	}
	if decodeErr := e.BindBody(&updates); decodeErr != nil {
		return e.BadRequestError("the project update must be a JSON object", decodeErr)
	}

	if updates.Language != "" && !projectLanguages[updates.Language] {
		return e.BadRequestError("language must be zh or en", nil)
	}
	if updates.Temperature != nil && (*updates.Temperature < 0 || *updates.Temperature > 2) {
		return e.BadRequestError("temperature must be between 0 and 2", nil)
	}

	err := m.updateProjectDocument(func(document map[string]any) error {
		if updates.Language != "" {
			document["language"] = updates.Language
		}

		llm, ok := document["llm"].(map[string]any)
		if !ok {
			llm = map[string]any{}
			document["llm"] = llm
		}

		if updates.Stream != nil {
			llm["stream"] = *updates.Stream
		}
		if updates.Temperature != nil {
			llm["temperature"] = *updates.Temperature
		}

		return nil
	})
	if err != nil {
		return e.InternalServerError("could not write "+projectFileName, err)
	}

	return e.JSON(http.StatusOK, map[string]any{"ok": true})
}

// studioProjectLanguageHandler is upstream's first-run language write.
func (m *Module) studioProjectLanguageHandler(e *core.RequestEvent) error {
	if err := requireAdministrator(e); err != nil {
		return err
	}

	var body struct {
		Language string `json:"language"`
	}
	if decodeErr := e.BindBody(&body); decodeErr != nil {
		return e.BadRequestError("the language body must be JSON", decodeErr)
	}
	if !projectLanguages[body.Language] {
		return e.BadRequestError("language must be zh or en", nil)
	}

	if err := m.setProjectLanguage(body.Language); err != nil {
		return e.InternalServerError("could not write "+projectFileName, err)
	}

	return e.JSON(http.StatusOK, map[string]any{"ok": true, "language": body.Language})
}
