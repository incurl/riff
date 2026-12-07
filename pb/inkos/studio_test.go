package inkos

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStudio_TheMuxBuildsWithEveryStudioRoute pins the route-registration trap.
//
// The module registers methoded patterns beside the host's method-less SPA
// catch-all. A method-less registration here would panic `http.ServeMux` at startup
// and take the instance down, which is why this test builds the real mux rather than
// asserting on the registration code.
func TestStudio_TheMuxBuildsWithEveryStudioRoute(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	require.NotNil(t, mux)
}

// TestStudio_TheBookListIsStudioShaped pins the wire format.
//
// The SPA reads `books[].chaptersWritten` and destructures `incompleteWorkIds`; a
// response that omitted either would break the sidebar without any error the page
// could report.
func TestStudio_TheBookListIsStudioShaped(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studioauthor")
	mux := mountTestModule(t, app)

	create := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Studio Book"}`)
	require.Equal(t, http.StatusCreated, create.Code, create.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(create.Body.Bytes(), &created))
	bookID, isString := created["id"].(string)
	require.True(t, isString, "the create response must carry a string id")
	require.NotEmpty(t, bookID)

	list := call(t, mux, http.MethodGet, "/ink/api/v1/books", token, "")
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())

	var payload struct {
		Books []struct {
			ID              string `json:"id"`
			Title           string `json:"title"`
			ChaptersWritten int    `json:"chaptersWritten"`
		} `json:"books"`
		IncompleteWorkIDs []string `json:"incompleteWorkIds"`
	}
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &payload))

	require.Len(t, payload.Books, 1)
	assert.Equal(t, bookID, payload.Books[0].ID)
	assert.Equal(t, "Studio Book", payload.Books[0].Title)
	assert.Equal(t, 0, payload.Books[0].ChaptersWritten)

	// The companion key must be PRESENT even when empty: the SPA destructures it.
	require.NotNil(t, payload.IncompleteWorkIDs, "incompleteWorkIds must be present, not absent")
	assert.Empty(t, payload.IncompleteWorkIDs)
}

// TestStudio_AnUnportedRouteIsRefusedNotServedTheSPA pins the catch-all trap.
//
// An unrouted path answers 200 with the Memos SPA's index.html, which Studio's
// request helper parses as data. The refusal must be JSON and must NOT be a 2xx.
func TestStudio_AnUnportedRouteIsRefusedNotServedTheSPA(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studiorefusal")
	mux := mountTestModule(t, app)

	for _, path := range []string{
		"/ink/api/v1/daemon",
		"/ink/api/v1/daemon/start",
		"/ink/api/v1/services",
		"/ink/api/v1/project",
		"/ink/api/v1/works",
	} {
		response := call(t, mux, http.MethodGet, path, token, "")

		assert.Equal(t, http.StatusNotImplemented, response.Code, path)
		assert.Contains(t, response.Header().Get("Content-Type"), "application/json", path)
		assert.NotContains(t, response.Body.String(), "<!DOCTYPE html", path)

		var body map[string]any
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body), path)
		assert.Equal(t, "not implemented on this instance", body["error"], path)
		assert.NotEmpty(t, body["capability"], path)
		assert.NotEmpty(t, body["reason"], path)
	}
}

// TestStudio_AnUnportedRouteStillRequiresAuth pins that a refusal leaks nothing.
//
// The refusal names which capabilities an instance has; an anonymous caller must not
// learn that, so authentication is checked before the refusal is written.
func TestStudio_AnUnportedRouteStillRequiresAuth(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	response := call(t, mux, http.MethodGet, "/ink/api/v1/services", "", "")
	assert.Equal(t, http.StatusUnauthorized, response.Code)
	assert.NotContains(t, response.Body.String(), "not implemented")
}

// TestStudio_TheChapterReadReturnsTheFileUnchanged pins the reader contract.
//
// Studio renders the Markdown itself, so the route must return the file's text — not
// the body with its heading lifted, which is what this module's EXPORT wants.
func TestStudio_TheChapterReadReturnsTheFileUnchanged(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studioreader")
	mux := mountTestModule(t, app)

	create := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Reader"}`)
	require.Equal(t, http.StatusCreated, create.Code, create.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(create.Body.Bytes(), &created))
	bookID, isString := created["id"].(string)
	require.True(t, isString, "the create response must carry a string id")

	module := moduleFor(t, app)
	require.NoError(t, module.writeChapter(bookID, 1, "# Chapter One\n\nThe prose.\n"))

	read := call(t, mux, http.MethodGet, "/ink/api/v1/books/"+bookID+"/chapters/1", token, "")
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())

	var payload struct {
		ChapterNumber int    `json:"chapterNumber"`
		Filename      string `json:"filename"`
		Content       string `json:"content"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &payload))

	assert.Equal(t, 1, payload.ChapterNumber)
	assert.Equal(t, "0001.md", payload.Filename)
	assert.Equal(t, "# Chapter One\n\nThe prose.\n", payload.Content,
		"the heading must survive: Studio renders the document it wrote")
}

// TestStudio_TheBookReadOffersTheNextChapter pins the write affordance.
//
// `nextChapter` is what the SPA uses to decide whether "write next" is offered, and
// it must be one past the highest chapter ON DISK — not one past the count, or a
// book whose chapter 3 was deleted would be offered chapter 3 again and collide
// with the reducer's no-skipped-chapter rule.
func TestStudio_TheBookReadOffersTheNextChapter(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studionext")
	mux := mountTestModule(t, app)

	create := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Next"}`)
	require.Equal(t, http.StatusCreated, create.Code, create.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(create.Body.Bytes(), &created))
	bookID, isString := created["id"].(string)
	require.True(t, isString, "the create response must carry a string id")

	module := moduleFor(t, app)
	// Chapters 1 and 3: the GAP is the point. The next chapter must be 4, not 3.
	require.NoError(t, module.writeChapter(bookID, 1, "# One\n"))
	require.NoError(t, module.writeChapter(bookID, 3, "# Three\n"))

	read := call(t, mux, http.MethodGet, "/ink/api/v1/books/"+bookID, token, "")
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())

	var payload struct {
		Chapters []struct {
			Number int `json:"number"`
		} `json:"chapters"`
		NextChapter int `json:"nextChapter"`
	}
	require.NoError(t, json.Unmarshal(read.Body.Bytes(), &payload))

	assert.Len(t, payload.Chapters, 2)
	assert.Equal(t, 4, payload.NextChapter,
		"nextChapter must be one past the HIGHEST chapter, not one past the count")
}

// TestStudio_TheTruthListingIsReadOnly pins the delta-only rule at the edge.
//
// Studio's truth view can PUT a file back. This port's only mutation path is
// /delta, so every entry must be marked read-only with the machine-readable reason
// the SPA branches on.
func TestStudio_TheTruthListingIsReadOnly(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "studiotruth")
	mux := mountTestModule(t, app)

	create := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Truth"}`)
	require.Equal(t, http.StatusCreated, create.Code, create.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(create.Body.Bytes(), &created))
	bookID, isString := created["id"].(string)
	require.True(t, isString, "the create response must carry a string id")

	response := call(t, mux, http.MethodGet, "/ink/api/v1/books/"+bookID+"/truth", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	var payload struct {
		Files []struct {
			Name           string `json:"name"`
			ReadOnly       bool   `json:"readonly"`
			ReadOnlyReason string `json:"readonlyReason"`
		} `json:"files"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))

	require.NotEmpty(t, payload.Files, "a created book has truth files")

	for _, file := range payload.Files {
		assert.True(t, file.ReadOnly, file.Name)
		assert.Equal(t, truthReadOnlyReason, file.ReadOnlyReason, file.Name)
	}
}

// TestStudio_AnotherAccountsBookIsNotFound pins the ownership boundary.
func TestStudio_AnotherAccountsBookIsNotFound(t *testing.T) {
	app := newTestApp(t)
	_, ownerToken := newTestUser(t, app, "studioowner")
	_, otherToken := newTestUser(t, app, "studioother")
	mux := mountTestModule(t, app)

	create := call(t, mux, http.MethodPost, "/ink/api/books", ownerToken, `{"title":"Private"}`)
	require.Equal(t, http.StatusCreated, create.Code, create.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(create.Body.Bytes(), &created))
	bookID, isString := created["id"].(string)
	require.True(t, isString, "the create response must carry a string id")

	for _, path := range []string{
		"/ink/api/v1/books/" + bookID,
		"/ink/api/v1/books/" + bookID + "/truth",
		"/ink/api/v1/books/" + bookID + "/chapters/1",
	} {
		response := call(t, mux, http.MethodGet, path, otherToken, "")
		assert.Equal(t, http.StatusNotFound, response.Code, path)
	}
}

// TestStudio_TheShellIsServedAtTheStudioRoot pins the front end's entry point.
func TestStudio_TheShellIsServedAtTheStudioRoot(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	for _, path := range []string{"/ink/studio", "/ink/studio/"} {
		response := call(t, mux, http.MethodGet, path, "", "")
		require.Equal(t, http.StatusOK, response.Code, path)
		assert.Contains(t, response.Header().Get("Content-Type"), "text/html", path)
		assert.Contains(t, response.Body.String(), "InkOS Studio", path)
	}
}

// TestStudio_TheTruthPreviewCutsOnARuneBoundary pins the multi-byte cut.
//
// This module writes Chinese books. A preview cut mid-rune would be invalid UTF-8 in
// the JSON response, which a strict decoder rejects.
func TestStudio_TheTruthPreviewCutsOnARuneBoundary(t *testing.T) {
	// Each of these runes is 3 bytes, so a 200-byte cut lands mid-rune.
	content := strings.Repeat("中", 100)
	require.Greater(t, len(content), truthPreviewBytes)

	preview := truthPreview(content)
	require.NotEmpty(t, preview)

	assert.True(t, len(preview) <= truthPreviewBytes)
	assert.True(t, isRuneStart(preview[len(preview)-1]) || len(preview) < truthPreviewBytes,
		"the preview must not end mid-rune")

	// The decisive property: it is valid UTF-8.
	assert.True(t, json.Valid([]byte(`"`+preview+`"`)), "the preview must be valid UTF-8")
}

// TestStudio_TheBuiltAssetsAreServedFromTheEmbeddedTree pins the REAL build.
//
// # Why this test exists, and why the others did not catch the bug it was written for
//
// Every other test here passes with the TRACKED FALLBACK SHELL, which serves
// happily whether or not a Studio build is embedded. The asset route was wrong — it
// prepended `assets/` to a wildcard that already sat beneath `assets/` — so every
// real asset answered 404 while the whole suite was green. A workbench that boots
// and then cannot load its own script is the failure mode a fallback makes invisible,
// so this test SKIPS rather than passes when no build is present, and asserts on a
// file it reads out of the embedded tree.
func TestStudio_TheBuiltAssetsAreServedFromTheEmbeddedTree(t *testing.T) {
	assets, err := loadStudioAssets()
	require.NoError(t, err)

	if !assets.hasBuild() {
		t.Skip("no Studio build is embedded in this tree; run scripts/build_inkos_studio.sh")
	}

	app := newTestApp(t)
	mux := mountTestModule(t, app)

	shell := call(t, mux, http.MethodGet, "/ink/studio", "", "")
	require.Equal(t, http.StatusOK, shell.Code)
	body := shell.Body.String()
	require.Contains(t, body, "InkOS Studio")

	// The shell must reference the module's prefix, never the host root: a
	// root-absolute `/assets/...` would ask the Memos SPA for Studio's script.
	require.NotContains(t, body, `src="/assets/`, "assets must not be root-absolute")
	require.Contains(t, body, "/ink/studio/assets/")

	// Pull the script name out of the shell and fetch it for real.
	start := strings.Index(body, "/ink/studio/assets/")
	require.GreaterOrEqual(t, start, 0)
	rest := body[start:]
	end := strings.Index(rest, `"`)
	require.Greater(t, end, 0)
	assetPath := rest[:end]

	response := call(t, mux, http.MethodGet, assetPath, "", "")
	require.Equal(t, http.StatusOK, response.Code, assetPath)
	assert.Contains(t, response.Header().Get("Content-Type"), "javascript", assetPath)
	assert.Contains(t, response.Header().Get("Cache-Control"), "immutable")
	assert.NotEmpty(t, response.Body.Bytes())
}

// TestStudio_AnAssetOutsideTheTreeIsRefused pins the traversal guard.
//
// # What the two forms actually do, and why both are asserted
//
// A PLAIN `../` never reaches the handler: `http.ServeMux` cleans the path and
// answers a 307 to the cleaned location, so the guard is not what stops it.
//
// A PERCENT-ENCODED `..%2f` does reach the handler, still encoded. `path.Clean` on
// that literal sees no `..` ELEMENT and passes it through, which is why the handler
// decodes before checking — and why this test asserts on the encoded spelling
// specifically. It is the only spelling that exercises the guard at all.
//
// The assertion is deliberately "not a 200", not "is a 404": the point is that no
// request may read a file outside the embedded asset tree, whatever status carries
// that refusal.
func TestStudio_AnAssetOutsideTheTreeIsRefused(t *testing.T) {
	assets, err := loadStudioAssets()
	require.NoError(t, err)

	if !assets.hasBuild() {
		t.Skip("no Studio build is embedded in this tree; run scripts/build_inkos_studio.sh")
	}

	app := newTestApp(t)
	mux := mountTestModule(t, app)

	for _, name := range []string{
		"..%2findex.html",      // reaches the handler encoded: the guard's real case
		"..%2Findex.html",      // the same, upper-case hex
		"..%2f..%2findex.html", // two levels
		"%2e%2e%2findex.html",  // the dots encoded as well
		"/etc/passwd",          // absolute
	} {
		response := call(t, mux, http.MethodGet, "/ink/studio/assets/"+name, "", "")

		assert.NotEqual(t, http.StatusOK, response.Code, name)
		assert.NotContains(t, response.Body.String(), "root:", name)
	}
}
