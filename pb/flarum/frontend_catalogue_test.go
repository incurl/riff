package flarum

import (
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/frontend"
)

// An extension's OWN catalogue.
//
// **AN EXTENSION WITHOUT ONE RENDERS ITS RAW KEYS.** The shell adds the core
// catalogue plus the ACTIVE locale's, and neither carries an extension's
// namespace — so a `trans()` call in a plugin bundle with no catalogue of its
// own resolves to nothing and the UI shows the key itself. That is what
// shipped: the lock and sticky badges read
// "flarum-lock.forum.discussion_controls.lock_button", the suspend dialog read
// its field keys, and the likes notification and its grid row read theirs.
//
// It is invisible to every Go test of the ROUTES (the endpoints all answered)
// and to the bundle tests (the script loaded and ran), which is why it needs
// its own pin: the transcript of a boot says nothing about whether a label
// resolved.

// localePlugins are the extensions that ship their own catalogue.
//
// The polls extension is in the list because it shipped one FIRST — it is the
// reference implementation, and the four below had the same gap.
//
// The subscriptions extension is here for the same reason: its bundle asks
// for `flarum-subscriptions.forum.…` keys, and the shell adds the core
// catalogue plus the ACTIVE locale's — neither of which carries an
// extension's namespace.
var localePlugins = []string{"polls", "lock", "sticky", "suspend", "likes", "subscriptions", "ledger"}

// TestFrontendBundles_EveryPluginWithLabelsShipsItsCatalogue pins that the
// catalogue is embedded and advertised.
func TestFrontendBundles_EveryPluginWithLabelsShipsItsCatalogue(t *testing.T) {
	assets, err := frontend.Load()
	require.NoError(t, err)

	if !assets.HasBuild() {
		t.Skip("the forum frontend has not been built; run scripts/build_flarum_spa.sh")
	}

	_, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/", "", nil)
	require.Equal(t, http.StatusOK, recorder.Code)
	body := recorder.Body.String()

	for _, plugin := range localePlugins {
		name := "plugins/" + plugin + "/forum-en.js"

		require.True(t, assets.Exists(name),
			"%s must embed its own catalogue (%s); run scripts/build_flarum_spa.sh", plugin, name)

		// The shell must LOAD it as well as embed it: `trans()` runs while the
		// entry registers, and an unadvertised catalogue would never be added.
		require.Contains(t, body, "/forum/assets/"+name,
			"the shell must load %s's catalogue: %s", plugin, name)

		recorder := do(t, handler, http.MethodGet, "/forum/assets/"+name, "", nil)
		require.Equal(t, http.StatusOK, recorder.Code, "%s must serve", name)
		require.Contains(t, recorder.Body.String(), "addTranslations",
			"%s must be a compiled catalogue, not an empty file", name)
	}
}

// TestFrontendBundles_TheCatalogueCoversTheKeysTheBundleUses pins the half a
// human notices.
//
// A catalogue that is embedded and loaded but MISSING a key leaves that one
// label raw, and nothing fails: the string is simply the key. So every
// `flarum-<plugin>.` key the bundle's source names must be in the compiled
// catalogue.
func TestFrontendBundles_TheCatalogueCoversTheKeysTheBundleUses(t *testing.T) {
	assets, err := frontend.Load()
	require.NoError(t, err)

	if !assets.HasBuild() {
		t.Skip("the forum frontend has not been built; run scripts/build_flarum_spa.sh")
	}

	keyPattern := regexp.MustCompile(`['"` + "`" + `](flarum-[a-z]+\.(?:forum|lib)\.[\w.\-]+)['"` + "`" + `]`)

	for _, plugin := range localePlugins {
		plugin := plugin

		t.Run(plugin, func(t *testing.T) {
			catalogue, err := fs.ReadFile(assets.FS(), "plugins/"+plugin+"/forum-en.js")
			require.NoError(t, err, "%s must carry a catalogue", plugin)

			// The `lib` namespace is the shared one; an extension's own labels
			// are `forum`.
			var missing []string
			seen := map[string]struct{}{}

			for _, source := range jsSourcesUnderTest(t, plugin) {
				for _, match := range keyPattern.FindAllStringSubmatch(source, -1) {
					key := match[1]
					if !strings.HasPrefix(key, "flarum-"+plugin+".") {
						continue
					}
					if _, ok := seen[key]; ok {
						continue
					}
					seen[key] = struct{}{}

					if !strings.Contains(string(catalogue), `"`+key+`"`) {
						missing = append(missing, key)
					}
				}
			}

			assert.Empty(t, missing,
				"%s's catalogue must carry every key its bundle names, or those labels render raw", plugin)
		})
	}
}

// jsSourcesUnderTest reads a plugin's bundle sources.
//
// The keys live in the SOURCE, not the built bundle: a minifier rewrites the
// string literals' quoting and spacing, and reading the source is what makes
// the assertion legible when it fails.
func jsSourcesUnderTest(t *testing.T, plugin string) []string {
	t.Helper()

	dir := "frontend/packages/plugins/" + plugin + "/js"

	entries, err := os.ReadDir(dir)
	require.NoError(t, err, "the %s bundle sources must exist", plugin)

	sources := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") {
			continue
		}

		contents, err := os.ReadFile(dir + "/" + entry.Name())
		require.NoError(t, err)

		sources = append(sources, string(contents))
	}

	return sources
}
