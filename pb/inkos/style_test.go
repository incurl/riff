package inkos

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/style"
	"github.com/incurl/riff/pb/jobs"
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

// TestStyle_TheAnalysisBecomesAGuide pins the read side of the wiring.
//
// # Why a GUIDE and not the source
//
// The writer is handed the analysis, never the reference: it carries
// instructions ("keep the narrator close to the body's sensations") and none of
// the source's names, wording or scene order. A writer handed the source writes a
// costume; a writer handed the instructions writes its own prose.
func TestStyle_TheAnalysisBecomesAGuide(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	module := NewModule(app, Options{Version: "test"})

	// The fingerprint the analysis would have written. The dimension must be one
	// Format renders, or the guide would come back empty and this test would pass
	// for the wrong reason.
	require.NoError(t, module.writeStyleFingerprint(bookID, "harbour", &style.Fingerprint{
		Traits: []style.Trait{
			{
				Dimension:   style.DimensionNarrativeDistance,
				Instruction: "Keep the narrator close to the body's sensations.",
				Evidence:    []string{"Marin arrived before dawn."},
			},
		},
		AnchoredTraits: 1,
	}))

	guide := module.styleGuideFor(bookID, "harbour")

	require.Contains(t, guide, "Keep the narrator close to the body's sensations",
		"the guide must carry the trait's INSTRUCTION — that is the thing a writer acts on")
	assert.NotContains(t, guide, "Marin arrived",
		"the guide must not carry the source's own prose: an instruction is craft, a quotation is the source")
}

// TestStyle_AGuideForAMissingAnalysisIsEmpty pins the ordinary case.
//
// An author can write a chapter before (or without) an analysis running. That is
// a book written without a reference, not a failure — so the guide is empty and
// no error is raised.
func TestStyle_AGuideForAMissingAnalysisIsEmpty(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "author")
	mux := mountTestModule(t, app)

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	module := NewModule(app, Options{Version: "test"})

	assert.Empty(t, module.styleGuideFor(bookID, "never-analysed"))
	assert.Empty(t, module.styleGuideFor(bookID, ""), "no id means no guide")
}

// TestStyle_AGuideIsRefusedAPathShapedId pins the traversal guard on the READ side.
//
// The fingerprint path is read by the chapter worker from a queued id, so it
// cannot rely on the create route's validation. A guard on only one of the two
// files named from the same id is a guard on neither.
func TestStyle_AGuideIsRefusedAPathShapedId(t *testing.T) {
	app := newTestApp(t)
	_, token := newTestUser(t, app, "author")
	mux := mountTestModule(t, app)

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	module := NewModule(app, Options{Version: "test"})

	assert.Empty(t, module.styleGuideFor(bookID, "../../../etc/passwd"),
		"a path-shaped id must not resolve to a file outside the book")
	assert.False(t, module.styleReferenceExists(bookID, "../../../etc/passwd"))
}

// TestStyle_TheChapterRouteRefusesAnUnknownStyle pins the door check.
//
// # Why the refusal happens before the queue
//
// A queued task that silently drafted without the guide its author chose would
// produce a chapter that LOOKS written and is not what was asked for, and the
// dashboard would report success. So a named-but-absent reference is a 400 at the
// door.
//
// # Why the SECOND call has no style at all
//
// The 202 proves the refusal is about the STYLE rather than about the route
// refusing writes — the same author, the same book, the same chapter, one field
// different. (Creating a real reference here would need a live model, because
// the create route analyses on the spot; the render side is pinned by
// `TestStyle_TheAnalysisBecomesAGuide` instead.)
func TestStyle_TheChapterRouteRefusesAnUnknownStyle(t *testing.T) {
	app := newTestApp(t)
	_, installErr := jobs.Install(app, jobs.Options{})
	require.NoError(t, installErr)
	require.NoError(t, Register(app, fakeOptions("http://127.0.0.1:1")))
	mux := buildMuxFor(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	refused := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/chapters/1/write", token,
		`{"brief":"begin","style":"no-such-reference"}`)
	require.Equal(t, http.StatusBadRequest, refused.Code, refused.Body.String())
	assert.Contains(t, refused.Body.String(), "style reference does not exist")

	accepted := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/chapters/1/write", token,
		`{"brief":"begin"}`)
	require.Equal(t, http.StatusAccepted, accepted.Code, accepted.Body.String())
}
