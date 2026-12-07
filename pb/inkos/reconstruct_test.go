package inkos

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReconstruct_ABookWithNoChaptersIsRefused pins the empty case.
//
// A book with no chapters has nothing to reconstruct, and saying so is better
// than queueing a task that cannot work.
func TestReconstruct_ABookWithNoChaptersIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Empty","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/reconstruct", token, "")
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestReconstruct_RunningWithoutAModelIsRefused pins the 503.
//
// A reconstruction with no model configured cannot run, and saying so is
// better than queueing a task that is certain to fail.
func TestReconstruct_RunningWithoutAModelIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	bookDir := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)
	require.NoError(t, os.MkdirAll(filepath.Join(bookDir, "chapters"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bookDir, "chapters", "0001.md"),
		[]byte("# The Opening\n\nMarin arrived.\n"), 0o644))

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/reconstruct", token, "")
	assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
}

// TestReconstruct_AnotherAccountCannotReconstructTheBook pins the ownership gate.
func TestReconstruct_AnotherAccountCannotReconstructTheBook(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, ownerToken := newTestUser(t, app, "author")
	_, strangerToken := newTestUser(t, app, "stranger")

	created := call(t, mux, http.MethodPost, "/ink/api/books", ownerToken, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/reconstruct", strangerToken, "")
	assert.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
}

// TestReconstruct_ABookWithNoReconstructionReportsNothing pins the empty report.
//
// A book that has not been reconstructed is a book with no report, and that is
// not an error — it is a state the report says so.
func TestReconstruct_ABookWithNoReconstructionReportsNothing(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	response := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/reconstruction", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	payload := decode(t, response)
	assert.Equal(t, false, payload["reconstructed"])
	assert.Nil(t, payload["report"])
}

// TestReconstruct_TheReportIsReadBack pins the report's round trip.
//
// The report is the operator's summary: what was reconstructed, what was left
// uncertain, and where the book may safely continue.
func TestReconstruct_TheReportIsReadBack(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"The Book","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	// A report on disk.
	bookDir := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)
	require.NoError(t, os.MkdirAll(bookDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(bookDir, "reconstruction.json"),
		[]byte(`{"report":{"chapters":2,"facts":5,"hooks":1,"conflicts":0,"continuationPoint":3},"conflicts":[]}`), 0o644))

	response := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/reconstruction", token, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	payload := decode(t, response)
	assert.Equal(t, true, payload["reconstructed"])

	report, isMap := payload["report"].(map[string]any)
	require.True(t, isMap)
	assert.Equal(t, float64(2), report["chapters"])
	assert.Equal(t, float64(3), report["continuationPoint"])
}
