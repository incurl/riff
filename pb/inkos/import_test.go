package inkos

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/epub"
)

// callBytes issues a request with a BINARY body.
//
// It is separate from `call` (which takes a string) because an EPUB is an archive:
// running it through a string helper would work and would hide the fact that the
// handler is reading bytes, not JSON.
func callBytes(t *testing.T, mux http.Handler, method, path, token string, body []byte) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/epub+zip")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)

	return recorder
}

// epubFixture writes a small two-chapter book and returns its bytes.
func epubFixture(t *testing.T) []byte {
	t.Helper()

	var buffer bytes.Buffer

	require.NoError(t, epub.Write(&buffer, epub.Book{
		Title:      "An Existing Manuscript",
		Language:   "en",
		Identifier: "urn:uuid:import-fixture",
		Chapters: []epub.Chapter{
			{Number: 1, Title: "The Harbour", XHTML: "<p>Marin arrived before dawn.</p>"},
			{Number: 2, Title: "The Crossing", XHTML: "<p>The boat left at noon.</p><p>Nobody waved.</p>"},
		},
	}))

	return buffer.Bytes()
}

// TestImport_AnEPUBBecomesTheBooksChapters pins the whole path.
//
// # Why the imported chapters become the book's OWN files
//
// Every later stage reads the chapters from disk: the reconstruction cites them, the
// export renders them, a chapter write counts from them. So the import is the one
// step that turns an existing manuscript into a book this module can work on — after
// which nothing else needs to know the prose arrived from an archive.
func TestImport_AnEPUBBecomesTheBooksChapters(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Imported","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	response := callBytes(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/import", token, epubFixture(t))
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())

	assert.Equal(t, float64(2), decode(t, response)["chapters"])

	directory := filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID, "chapters")

	first, err := os.ReadFile(filepath.Join(directory, "0001.md"))
	require.NoError(t, err, "the first chapter must be on disk")

	// The title heads the chapter ONCE. The reader leaves the document's heading in
	// the text, so a writer that prepended it would duplicate every title.
	assert.Equal(t, 1, strings.Count(string(first), "The Harbour"),
		"the title must appear once, not twice; got:\n%s", string(first))
	assert.True(t, strings.HasPrefix(string(first), "# The Harbour\n\n"),
		"the chapter must open with its heading; got:\n%s", string(first))
	assert.Contains(t, string(first), "Marin arrived before dawn.")

	second, err := os.ReadFile(filepath.Join(directory, "0002.md"))
	require.NoError(t, err, "the second chapter must be on disk")
	assert.Contains(t, string(second), "Nobody waved.")
}

// TestImport_ABookWithChaptersRefuses pins the no-merge rule.
//
// An import is not a merge: overwriting prose the author already has would be data
// loss reported as success.
func TestImport_ABookWithChaptersRefuses(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Imported","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	first := callBytes(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/import", token, epubFixture(t))
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())

	second := callBytes(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/import", token, epubFixture(t))
	assert.Equal(t, http.StatusBadRequest, second.Code, second.Body.String())
	assert.Contains(t, second.Body.String(), "already has chapters")
}

// TestImport_ABadArchiveIsRefused pins the parse answer.
func TestImport_ABadArchiveIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Imported","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	response := callBytes(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/import", token,
		[]byte("this is not an archive at all"))
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "EPUB")

	// And nothing was written: a refused import leaves no half-book.
	entries, err := os.ReadDir(filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID, "chapters"))
	if err == nil {
		assert.Empty(t, entries, "a refused import must write nothing")
	}
}

// TestImport_AnEmptyBodyIsRefused pins the empty-request answer.
func TestImport_AnEmptyBodyIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	created := call(t, mux, http.MethodPost, "/ink/api/books", token, `{"title":"Imported","language":"en"}`)
	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)

	response := callBytes(t, mux, http.MethodPost, "/ink/api/books/"+bookID+"/import", token, nil)
	assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
}

// TestDropOpeningLine pins the duplicate-title guard.
func TestDropOpeningLine(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		title string
		want  string
	}{
		{"the title is the first line", "The Harbour\n\nMarin arrived.", "The Harbour", "Marin arrived."},
		{"the title is the only line", "The Harbour", "The Harbour", ""},
		{"prose that is not the title is kept", "Marin arrived.\n\nMore.", "The Harbour", "Marin arrived.\n\nMore."},
		{"prose whose first line differs is kept", "Marin\narrived.", "The Harbour", "Marin\narrived."},
	}

	for _, probe := range cases {
		t.Run(probe.name, func(t *testing.T) {
			assert.Equal(t, probe.want, dropOpeningLine(probe.text, probe.title))
		})
	}
}
