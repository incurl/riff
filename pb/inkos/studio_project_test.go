package inkos

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectConfigPathFor is where the module reads and writes its manifest.
//
// It is derived here rather than read off the module on purpose: the PATH is the
// operator-facing contract (a file an administrator can create by hand), so a test
// that asked the module for it would keep passing after the layout moved.
func projectConfigPathFor(app core.App) string {
	return filepath.Join(app.DataDir(), "storage", "inkos", projectFileName)
}

// writeProjectManifest seeds the manifest as an operator would.
func writeProjectManifest(t *testing.T, app core.App, body string) {
	t.Helper()

	path := projectConfigPathFor(app)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

// TestStudioProject_AnAbsentManifestBootsWithTheInstancesModel pins the boot path.
//
// The SPA renders a full-screen error instead of the application when this route
// fails, so an instance with no `inkos.json` must still answer a configuration. It
// was on the unported list, which is why every `ravine` visit to /ink/studio showed
// "Failed to load project config — check that inkos.json … and retry".
func TestStudioProject_AnAbsentManifestBootsWithTheInstancesModel(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studioproject")
	mux := mountTestModule(t, app)

	response := call(t, mux, http.MethodGet, "/ink/api/v1/project", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Header().Get("Content-Type"), "application/json")
	assert.NotContains(t, response.Body.String(), "<!DOCTYPE html")

	body := decode(t, response)
	assert.Equal(t, "en", body["language"])
	assert.Equal(t, true, body["languageExplicit"])
	// The provider is a name this port can always answer; the model is empty until
	// an administrator configures one, and the Studio renders the blank honestly.
	assert.Equal(t, "openai", body["provider"])
	assert.Equal(t, "", body["model"])
}

// TestStudioProject_TheManifestBesideTheBooksIsRead pins upstream's layout.
//
// The project root is the directory the module's `books/` hangs off, so a manifest
// dropped beside it is read exactly as upstream reads one one level above its books.
func TestStudioProject_TheManifestBesideTheBooksIsRead(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studiomanifest")
	mux := mountTestModule(t, app)

	writeProjectManifest(t, app, `{
  "name": "night-train",
  "version": "0.1.0",
  "language": "zh",
  "llm": {
    "provider": "custom",
    "service": "custom",
    "configSource": "studio",
    "baseUrl": "https://llm.example.org/v1",
    "model": "prose-1",
    "apiFormat": "chat",
    "stream": false,
    "temperature": 0.7
  },
  "notify": [],
  "daemon": {"schedule": {"radarCron": "0 */6 * * *", "writeCron": "*/15 * * * *"}, "maxConcurrentBooks": 3}
}`)

	body := decode(t, call(t, mux, http.MethodGet, "/ink/api/v1/project", token, ""))

	assert.Equal(t, "night-train", body["name"])
	assert.Equal(t, "zh", body["language"])
	assert.Equal(t, "custom", body["provider"])
	assert.Equal(t, "prose-1", body["model"])
	assert.Equal(t, "https://llm.example.org/v1", body["baseUrl"])
	assert.Equal(t, false, body["stream"])
	assert.Equal(t, 0.7, body["temperature"])
}

// TestStudioProject_AnInvalidManifestNamesTheFile pins the one actionable failure.
//
// The SPA renders whatever this message says on its error screen, so it has to name
// the file and where it lives — the generic "check that inkos.json exists" hint
// cannot be followed by a reader who does not know which directory is meant.
func TestStudioProject_AnInvalidManifestNamesTheFile(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studiobroken")
	mux := mountTestModule(t, app)

	writeProjectManifest(t, app, `{"name": "half"`)

	response := call(t, mux, http.MethodGet, "/ink/api/v1/project", token, "")
	require.Equal(t, http.StatusInternalServerError, response.Code)

	body := decode(t, response)
	assert.Equal(t, "PROJECT_CONFIG_INVALID", body["error"])
	assert.Contains(t, body["message"], "inkos.json")
	assert.Contains(t, body["path"], filepath.Join("storage", "inkos", "inkos.json"))
}

// TestStudioProject_AnAdministratorSetsTheLanguage pins the write path.
//
// The manifest is instance-wide, so this is the administrator's file; the Studio's
// own header offers the pair, and the first-run picker posts the same value here.
// The write must CREATE the file when it is absent (an instance that never ran
// `inkos init` still has to be switchable) and must not drop keys this port does not
// model, which is why the document is merged rather than re-marshalled from a struct.
func TestStudioProject_AnAdministratorSetsTheLanguage(t *testing.T) {
	app := newTestApp(t)
	_, adminToken := newTestAdmin(t, app, "admin@example.com")
	mux := mountTestModule(t, app)

	writeProjectManifest(t, app, `{"name":"night-train","language":"zh","detection":{"enabled":true}}`)

	response := call(t, mux, http.MethodPost, "/ink/api/v1/project/language", adminToken, `{"language":"en"}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	body := decode(t, response)
	assert.Equal(t, true, body["ok"])
	assert.Equal(t, "en", body["language"])

	stored, err := os.ReadFile(projectConfigPathFor(app))
	require.NoError(t, err)
	assert.Contains(t, string(stored), `"language": "en"`)
	// A key this port has never modelled survives, because the document is merged.
	assert.Contains(t, string(stored), `"detection"`)

	// The next boot reads what the write stored.
	_, memberToken := newTestUser(t, app, "studioreader")
	readBody := decode(t, call(t, mux, http.MethodGet, "/ink/api/v1/project", memberToken, ""))
	assert.Equal(t, "en", readBody["language"])
}

// TestStudioProject_AMemberMayNotSetTheLanguage pins the gate, and the reason.
//
// The file is shared by every account, so a member rewriting it would change the
// Studio's language for everybody — which is the administrator's decision, not a
// preference the UI may take from whoever clicks first.
func TestStudioProject_AMemberMayNotSetTheLanguage(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studiomember")
	mux := mountTestModule(t, app)

	for _, probe := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/ink/api/v1/project/language", `{"language":"zh"}`},
		{http.MethodPut, "/ink/api/v1/project", `{"stream":false}`},
	} {
		response := call(t, mux, probe.method, probe.path, token, probe.body)
		assert.Equal(t, http.StatusForbidden, response.Code, probe.path)
	}

	_, statErr := os.Stat(projectConfigPathFor(app))
	assert.True(t, os.IsNotExist(statErr), "a refused write must not create the manifest")
}

// TestStudioProject_AProjectSubresourceIsRefused pins the one-level-in refusal.
//
// The group is served now, so its SUBRESOURCES are what would otherwise fall through
// to the SPA shell with a 200 that the client parses as JSON.
func TestStudioProject_AProjectSubresourceIsRefused(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studiosubroute")
	mux := mountTestModule(t, app)

	for _, path := range []string{
		"/ink/api/v1/project/detection",
		"/ink/api/v1/project/model-overrides",
		"/ink/api/v1/project/files/cover.png",
	} {
		response := call(t, mux, http.MethodGet, path, token, "")

		assert.Equal(t, http.StatusNotImplemented, response.Code, path)
		assert.Contains(t, response.Header().Get("Content-Type"), "application/json", path)

		body := decode(t, response)
		assert.Equal(t, "project", body["capability"], path)
		assert.NotEmpty(t, body["reason"], path)
	}
}

// TestStudioProject_AnEmptyModelMeansUnset pins the overlay rule.
//
// `inkos init` writes `"model": ""` deliberately — upstream fills it from its own
// service configuration. Decoding a manifest straight into the defaults would let
// that empty string erase the model an administrator configured, and the Studio would
// report an empty model on an instance that writes chapters perfectly well.
func TestStudioProject_AnEmptyModelMeansUnset(t *testing.T) {
	app := newTestApp(t)
	_, adminToken := newTestAdmin(t, app, "admin@example.com")
	_, memberToken := newTestUser(t, app, "studiooverlay")
	mux := mountTestModule(t, app)

	saved := call(t, mux, http.MethodPut, "/ink/api/settings", adminToken, aValidSettingsBody)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())

	// The shape `inkos init` writes: a name and a language, and an llm block that
	// names the provider but leaves the endpoint and the model empty.
	writeProjectManifest(t, app, `{
  "name": "night-train",
  "version": "0.1.0",
  "language": "en",
  "llm": {"provider": "openai", "service": "custom", "configSource": "studio", "baseUrl": "", "model": "", "apiFormat": "chat", "stream": true},
  "notify": []
}`)

	body := decode(t, call(t, mux, http.MethodGet, "/ink/api/v1/project", memberToken, ""))

	assert.Equal(t, "night-train", body["name"], "the file's name wins")
	assert.Equal(t, "gpt-4o", body["model"], "an empty model falls back to the configured one")
	assert.Equal(t, "https://api.openai.com/v1", body["baseUrl"], "an empty base URL falls back too")
}
