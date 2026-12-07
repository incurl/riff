package inkos

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/translation"
)

// TestTranslation_TheProjectIsBuiltFromTheBook pins the source.
//
// A translation project is built from the book's OWN chapters, so the thing being
// translated is the thing the pipeline wrote. A separate source would be a second
// copy of the text, and the two would drift.
func TestTranslation_TheProjectIsBuiltFromTheBook(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Long Road","language":"en"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	// Two chapters on disk.
	bookDir := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)
	require.NoError(t, os.MkdirAll(filepath.Join(bookDir, "chapters"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bookDir, "chapters", "0001.md"),
		[]byte("# The Opening\n\nShe leaves at dawn.\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(bookDir, "chapters", "0002.md"),
		[]byte("# The Return\n\nShe comes back at dusk.\n"), 0o644))

	// The project is created.
	translated := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/translations", token,
		`{"target_language":"zh"}`)
	require.Equal(t, http.StatusCreated, translated.Code, translated.Body.String())

	payload := decode(t, translated)
	assert.Equal(t, "en", payload["source_language"], "the source language is the book's")
	assert.Equal(t, "zh", payload["target_language"])

	chapters, isSlice := payload["chapters"].([]any)
	require.True(t, isSlice, "the payload must carry the chapters")
	assert.Len(t, chapters, 2, "the book has two chapters")
}

// TestTranslation_TheSourceIsSeparateFromTheTranslation pins the layout.
//
// The source is never overwritten by a translation: a translation that overwrote
// its source would destroy the only copy of the text the translation is checked
// against.
func TestTranslation_TheSourceIsSeparateFromTheTranslation(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Long Road","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	bookDir := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)
	require.NoError(t, os.MkdirAll(filepath.Join(bookDir, "chapters"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bookDir, "chapters", "0001.md"),
		[]byte("# The Opening\n\nProse.\n"), 0o644))

	require.Equal(t, http.StatusCreated,
		call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/translations", token, `{"target_language":"zh"}`).Code)

	// The SOURCE folder exists under the book's own directory.
	//
	// The `translated/` folder does NOT exist yet: it appears when a translation is
	// written, and a project that has never been translated has nothing there. That
	// is the correct state — the assertion would be pinning an empty directory that
	// the format does not require.
	translations := filepath.Join(bookDir, "translations", bookID)
	assert.DirExists(t, filepath.Join(translations, "source"))

	// And the source chapter is on disk, under `source/`.
	entries, err := os.ReadDir(filepath.Join(translations, "source"))
	require.NoError(t, err)
	assert.NotEmpty(t, entries, "the source chapters must be on disk")

	// The source and the translation are SEPARATE paths: a translation that
	// overwrote its source would destroy the only copy of the text the translation
	// is checked against.
	manifest := readTranslationManifest(t, filepath.Join(translations, "manifest.json"))
	for _, chapter := range manifest.Chapters {
		assert.NotEqual(t, chapter.SourcePath, chapter.TranslatedPath)
		assert.Contains(t, chapter.SourcePath, "/source/")
		assert.Contains(t, chapter.TranslatedPath, "/translated/")
	}
}

// TestTranslation_ABookWithNoChaptersIsRefused pins the empty case.
func TestTranslation_ABookWithNoChaptersIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Empty","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/translations", token, `{"target_language":"zh"}`)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestTranslation_AMissingTargetLanguageIsRefused pins the validation.
func TestTranslation_AMissingTargetLanguageIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Empty","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/translations", token, `{}`)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestTranslation_AnotherAccountCannotTranslateTheBook pins the ownership gate.
func TestTranslation_AnotherAccountCannotTranslateTheBook(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, ownerToken := newTestUser(t, app, "author")
	_, strangerToken := newTestUser(t, app, "stranger")

	created := call(t, mux, http.MethodPost, "/ink/api/books", ownerToken, `{"title":"The Long Road","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/translations", strangerToken,
		`{"target_language":"zh"}`)
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
}

// TestTranslation_ABookWithNoProjectListsNothing pins the empty list.
//
// A book that has not been translated is a book with no project, and that is not
// an error — it is a state the list reports as empty.
func TestTranslation_ABookWithNoProjectListsNothing(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Long Road","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/translations", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	translations, isSlice := decode(t, response)["translations"].([]any)
	require.True(t, isSlice)
	assert.Empty(t, translations)
}

// TestTranslation_RunningWithoutAModelIsRefused pins the 503.
//
// A translation with no model configured cannot run, and saying so is better than
// queueing a task that is certain to fail.
func TestTranslation_RunningWithoutAModelIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Long Road","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/translations/run", token, "")
	assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
}

// readTranslationManifest reads a project's manifest from disk.
func readTranslationManifest(t *testing.T, path string) translation.Manifest {
	t.Helper()

	content, err := os.ReadFile(path)
	require.NoError(t, err)

	var manifest translation.Manifest
	require.NoError(t, json.Unmarshal(content, &manifest))

	return manifest
}
