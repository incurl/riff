package inkos

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createBookForExport creates a book and returns its id and folder.
func createBookForExport(t *testing.T, app interface {
	DataDir() string
}, mux http.Handler, token string) (string, string) {
	t.Helper()

	created := call(t, mux, http.MethodPost, "/ink/api/books", token,
		`{"title":"The Long Road","language":"en"}`)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	bookID, isString := decode(t, created)["id"].(string)
	require.True(t, isString)
	require.NotEmpty(t, bookID)

	return bookID, filepath.Join(app.DataDir(), "storage", "inkos", "books", bookID)
}

// seedChapter writes a chapter file the way the pipeline would.
func seedChapter(t *testing.T, bookDir string, name, content string) {
	t.Helper()

	directory := filepath.Join(bookDir, "chapters")
	require.NoError(t, os.MkdirAll(directory, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(content), 0o644))
}

// openEPUB reads an export back.
func openEPUB(t *testing.T, payload []byte) *zip.Reader {
	t.Helper()

	reader, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	require.NoError(t, err, "the export is not a readable zip")

	return reader
}

// epubMember returns one file from an export.
func epubMember(t *testing.T, reader *zip.Reader, name string) string {
	t.Helper()

	for _, file := range reader.File {
		if file.Name != name {
			continue
		}

		handle, err := file.Open()
		require.NoError(t, err)

		content, err := io.ReadAll(handle)
		require.NoError(t, handle.Close())
		require.NoError(t, err)

		return string(content)
	}

	entries := make([]string, 0, len(reader.File))
	for _, file := range reader.File {
		entries = append(entries, file.Name)
	}
	require.FailNow(t, "missing from the export", "%s is not in %v", name, entries)

	return ""
}

// TestExport_TheBookIsAnEPUB drives the whole surface: the chapters on disk, the
// Markdown rendering, the EPUB writer and the HTTP response.
//
// It asserts the SHAPE rather than the status, because a route that does not exist in
// this app answers the SPA shell with a 200 — a green status would prove nothing.
func TestExport_TheBookIsAnEPUB(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	bookID, bookDir := createBookForExport(t, app, mux, token)

	// The fixture exercises three things at once: Markdown that must be RENDERED, raw
	// HTML that must be OMITTED, and the void elements that only become valid XHTML
	// once ToXHTML closes them.
	seedChapter(t, bookDir, "0001.md",
		"# The Opening\n\nIt begins with a **line**.\n\nA raw <br> element.\n\n---\n\n![a figure](fig.png)\n")
	seedChapter(t, bookDir, "0002.md", "# The Turning\n\nThe middle.\n")

	exported := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/export.epub", token, "")
	require.Equal(t, http.StatusOK, exported.Code, exported.Body.String())

	assert.Equal(t, "application/epub+zip", exported.Header().Get("Content-Type"))
	assert.Contains(t, exported.Header().Get("Content-Disposition"), "attachment")
	assert.Contains(t, exported.Header().Get("Content-Disposition"), "the-long-road.epub")

	reader := openEPUB(t, exported.Body.Bytes())

	// The mimetype is what makes it an EPUB rather than a zip, and it must come first.
	require.NotEmpty(t, reader.File)
	assert.Equal(t, "mimetype", reader.File[0].Name)
	assert.Equal(t, "application/epub+zip", epubMember(t, reader, "mimetype"))

	// Two chapters, in reading order, headed by the headings the prose opens with.
	first := epubMember(t, reader, "OEBPS/chapter-0001.xhtml")
	assert.Contains(t, first, "<h1>The Opening</h1>")
	assert.Contains(t, first, "<strong>line</strong>", "the Markdown must be rendered, not passed through")

	// Raw HTML is OMITTED rather than passed through, so a chapter cannot inject markup
	// into the book. That is the renderer's behaviour and it is why an author's own
	// text is safe to export.
	assert.NotContains(t, first, "<br>")
	assert.Contains(t, first, "raw HTML omitted")

	// The void elements Markdown DOES produce are closed: an EPUB content document is
	// XML, where an unclosed `<hr>` or `<img>` is a fatal parse error in a real reader.
	assert.Contains(t, first, "<hr/>", "a thematic break must be closed for XML")
	assert.Contains(t, first, `<img src="fig.png" alt="a figure"/>`,
		"an image must be closed for XML")

	// The heading appears ONCE: the prose's own `# Title` is lifted out into the
	// chapter's <h1>, and rendering the whole file as well would print it twice.
	// (The document's <title> carries it too, which is correct and not a duplicate.)
	assert.Equal(t, 1, strings.Count(first, "<h1>The Opening</h1>"))

	second := epubMember(t, reader, "OEBPS/chapter-0002.xhtml")
	assert.Contains(t, second, "<h1>The Turning</h1>")

	// The table of contents names both, in order.
	nav := epubMember(t, reader, "OEBPS/nav.xhtml")
	tocOrder := []string{"The Opening", "The Turning"}
	firstIndex := strings.Index(nav, tocOrder[0])
	secondIndex := strings.Index(nav, tocOrder[1])
	assert.Greater(t, firstIndex, -1)
	assert.Greater(t, secondIndex, firstIndex, "the contents must follow the reading order")
}

// TestExport_AnEmptyBookIsRefused pins the refusal.
//
// A book with no chapters would export as a valid archive with no pages in it, which
// opens as an empty book and explains nothing.
func TestExport_AnEmptyBookIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	bookID, _ := createBookForExport(t, app, mux, token)

	exported := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/export.epub", token, "")
	assert.Equal(t, http.StatusBadRequest, exported.Code, exported.Body.String())
}

// TestExport_AnotherAccountCannotExportTheBook pins the ownership gate.
func TestExport_AnotherAccountCannotExportTheBook(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, ownerToken := newTestUser(t, app, "author")
	_, strangerToken := newTestUser(t, app, "stranger")

	bookID, bookDir := createBookForExport(t, app, mux, ownerToken)
	seedChapter(t, bookDir, "0001.md", "# The Opening\n\nProse.\n")

	exported := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/export.epub", strangerToken, "")
	assert.Equal(t, http.StatusNotFound, exported.Code, exported.Body.String())
}

// TestExport_AnImageIsEmbeddedAndItsReferenceRewritten pins the embedding.
//
// A reader opens the ARCHIVE, so a reference to a file on disk points at nothing. The
// image must be inside the archive, the reference must point at the copy, and the
// manifest must declare the file.
func TestExport_AnImageIsEmbeddedAndItsReferenceRewritten(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	bookID, bookDir := createBookForExport(t, app, mux, token)

	// The picture lives in the book's assets tree, and the prose refers to it by the
	// name the author wrote.
	require.NoError(t, os.MkdirAll(filepath.Join(bookDir, "assets", "generated"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(bookDir, "assets", "generated", "fig.png"),
		[]byte("\x89PNG\r\n\x1a\nfake"), 0o644))

	seedChapter(t, bookDir, "0001.md", "# The Opening\n\nA figure:\n\n![a figure](fig.png)\n")

	exported := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/export.epub", token, "")
	require.Equal(t, http.StatusOK, exported.Code, exported.Body.String())

	reader := openEPUB(t, exported.Body.Bytes())

	// The bytes are IN the archive.
	image := epubMember(t, reader, "OEBPS/fig.png")
	assert.Contains(t, image, "PNG", "the image bytes must be in the archive")

	// The reference points at the copy, not at the workspace path.
	chapter := epubMember(t, reader, "OEBPS/chapter-0001.xhtml")
	assert.Contains(t, chapter, `src="fig.png"`, "the reference must resolve inside the archive")
	assert.NotContains(t, chapter, "assets/generated", "the reference must not name the workspace path")

	// The manifest declares it, or the reader has no reason to look at the file.
	pkg := epubMember(t, reader, "OEBPS/content.opf")
	assert.Contains(t, pkg, `href="fig.png"`)
	assert.Contains(t, pkg, "media-type=\"image/png\"")
}

// TestExport_AnImageThatCannotBeReadIsSkipped pins the failure mode.
//
// A picture the author referred to but nobody wrote is a blemish in the book, not a
// failed export: the chapter still reads, and the reference is left as the author
// wrote it.
func TestExport_AnImageThatCannotBeReadIsSkipped(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	bookID, bookDir := createBookForExport(t, app, mux, token)
	seedChapter(t, bookDir, "0001.md", "# The Opening\n\nA missing figure:\n\n![a figure](absent.png)\n")

	exported := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/export.epub", token, "")
	require.Equal(t, http.StatusOK, exported.Code, exported.Body.String())

	reader := openEPUB(t, exported.Body.Bytes())
	chapter := epubMember(t, reader, "OEBPS/chapter-0001.xhtml")
	assert.Contains(t, chapter, `src="absent.png"`, "the reference must be left as the author wrote it")
	assert.NotContains(t, epubMember(t, reader, "OEBPS/content.opf"), "absent.png")
}

// TestExport_AReferenceMayNotEscapeTheBook pins the traversal guard.
//
// The prose is text an author — or a model — wrote, so `../../..` must not read a file
// outside the workspace.
func TestExport_AReferenceMayNotEscapeTheBook(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	bookID, bookDir := createBookForExport(t, app, mux, token)

	// A file OUTSIDE the book folder, which a traversal would reach.
	outside := filepath.Join(app.DataDir(), "storage", "inkos", "secret.png")
	require.NoError(t, os.MkdirAll(filepath.Dir(outside), 0o755))
	require.NoError(t, os.WriteFile(outside, []byte("SECRET"), 0o644))

	seedChapter(t, bookDir, "0001.md", "# The Opening\n\n![sneaky](../../secret.png)\n")

	exported := call(t, mux, http.MethodGet, "/ink/api/books/"+bookID+"/export.epub", token, "")
	require.Equal(t, http.StatusOK, exported.Code, exported.Body.String())

	reader := openEPUB(t, exported.Body.Bytes())
	for _, file := range reader.File {
		handle, err := file.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(handle)
		require.NoError(t, handle.Close())
		require.NoError(t, err)

		assert.NotContains(t, string(content), "SECRET",
			"%s must not carry a file from outside the book", file.Name)
	}
}
