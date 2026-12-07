package inkos

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStyle_AReferenceIsStoredOnDisk pins the storage.
//
// The reference lives inside the book's OWN folder, so a reference travels with
// the book: an author who git-inits a workspace gets the reference in the same
// commit.
func TestStyle_AReferenceIsStoredOnDisk(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", token,
		`{"id":"harbour","text":"# The Harbour\n\nMarin arrived before dawn.\n"}`)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())

	path := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID, "styles", "harbour.md")
	content, err := os.ReadFile(path)
	require.NoError(t, err, "the reference must be on disk")
	assert.Contains(t, string(content), "Marin arrived before dawn.")
}

// TestStyle_ABookWithNoReferencesListsNothing pins the empty list.
//
// A book with no references is a book with an empty list, and that is not an
// error.
func TestStyle_ABookWithNoReferencesListsNothing(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/styles", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	references, isSlice := decode(t, response)["references"].([]any)
	require.True(t, isSlice)
	assert.Empty(t, references)
}

// TestStyle_AReferenceWithNoIdIsRefused pins the validation.
func TestStyle_AReferenceWithNoIdIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", token, `{"text":"Some prose."}`)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestStyle_AReferenceWithNoTextIsRefused pins the validation.
func TestStyle_AReferenceWithNoTextIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", token, `{"id":"harbour"}`)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestStyle_AnIdWithAPathInItIsRefused pins the traversal guard.
//
// The id names a file, so it must BE a name: a path with a separator in it
// would read outside the book's own folder.
func TestStyle_AnIdWithAPathInItIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", token,
		`{"id":"../escape","text":"Some prose."}`)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestStyle_AnotherAccountCannotAddAReference pins the ownership gate.
func TestStyle_AnotherAccountCannotAddAReference(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, ownerToken := newTestUser(t, app, "author")
	_, strangerToken := newTestUser(t, app, "stranger")

	created := call(t, mux, http.MethodPost, "/ink/api/books", ownerToken, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", strangerToken,
		`{"id":"harbour","text":"Some prose."}`)
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
}

// TestStyle_WithoutAModelTheReferenceIsStoredButNotAnalysed pins the report.
//
// A reference stored without a model is a reference with NO fingerprint — and
// the caller has to know which one they got, so the answer says so rather than
// returning an empty fingerprint that reads like a style with no traits.
func TestStyle_WithoutAModelTheReferenceIsStoredButNotAnalysed(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", token,
		`{"id":"harbour","text":"# The Harbour\n\nMarin arrived before dawn.\n"}`)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())

	payload := decode(t, response)
	assert.Equal(t, false, payload["analysed"], "the reference must say it was not analysed")
	assert.Nil(t, payload["fingerprint"], "an unanalysed reference must not carry a fingerprint")

	// And it is still on disk: the author's text is not lost to a missing model.
	path := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID, "styles", "harbour.md")
	_, err := os.Stat(path)
	assert.NoError(t, err)
}

// TestStyle_TheListCarriesTheTitle pins the title.
func TestStyle_TheListCarriesTheTitle(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	require.Equal(t, http.StatusCreated,
		call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/styles", token,
			`{"id":"harbour","text":"# The Harbour Passage\n\nMarin arrived before dawn.\n"}`).Code)

	response := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/styles", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	references, isSlice := decode(t, response)["references"].([]any)
	require.True(t, isSlice)
	require.Len(t, references, 1)

	reference, isMap := references[0].(map[string]any)
	require.True(t, isMap)
	assert.Equal(t, "harbour", reference["id"])
	assert.Equal(t, "The Harbour Passage", reference["title"])
}
