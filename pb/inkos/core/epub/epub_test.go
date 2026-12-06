package epub_test

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"github.com/incurl/riff/pb/inkos/core/epub"
)

// testBook is the fixture: two chapters, the second with no title.
func testBook() epub.Book {
	return epub.Book{
		Title:      "The Po-33 Book",
		Language:   "en",
		Identifier: "urn:uuid:1a2b3c4d-0000-4000-8000-000000000000",
		Author:     "Ada Lovelace",
		Chapters: []epub.Chapter{
			{Number: 1, Title: "The First Movement", XHTML: "<p>It begins.</p>"},
			{Number: 2, XHTML: "<p>And continues.</p>"},
		},
	}
}

// write renders the book and returns its bytes.
func write(t *testing.T, book epub.Book) []byte {
	t.Helper()

	var buffer bytes.Buffer
	if err := epub.Write(&buffer, book); err != nil {
		t.Fatalf("Write: %v", err)
	}

	return buffer.Bytes()
}

// open reads the archive back.
func open(t *testing.T, payload []byte) *zip.Reader {
	t.Helper()

	reader, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("the export is not a readable zip: %v", err)
	}

	return reader
}

// names lists the archive's members, for a failure message.
func names(reader *zip.Reader) []string {
	list := make([]string, 0, len(reader.File))
	for _, file := range reader.File {
		list = append(list, file.Name)
	}

	return list
}

// member returns one file's content.
func member(t *testing.T, reader *zip.Reader, name string) string {
	t.Helper()

	for _, file := range reader.File {
		if file.Name != name {
			continue
		}

		// Closed explicitly rather than deferred: this sits inside a loop, and a stack
		// of deferred closes would outlive the read it belongs to.
		handle, err := file.Open()
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}

		content, err := io.ReadAll(handle)
		if closeErr := handle.Close(); closeErr != nil {
			t.Fatalf("close %s: %v", name, closeErr)
		}
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}

		return string(content)
	}

	t.Fatalf("%s is missing from the archive; entries: %v", name, names(reader))

	return ""
}

// TestMimetypeIsTheFirstEntryAndStored pins the one structural rule of the format.
//
// A reader identifies an EPUB by this entry BEFORE it parses anything, so it must be
// first and it must be uncompressed. A deflated mimetype is a zip that some readers
// refuse outright, and the failure reads as a corrupt file rather than a bad export.
func TestMimetypeIsTheFirstEntryAndStored(t *testing.T) {
	reader := open(t, write(t, testBook()))

	first := reader.File[0]
	if first.Name != "mimetype" {
		t.Fatalf("the first entry is %q, want mimetype", first.Name)
	}
	if first.Method != zip.Store {
		t.Errorf("the mimetype entry uses method %d, want zip.Store (%d)", first.Method, zip.Store)
	}

	if content := member(t, reader, "mimetype"); content != "application/epub+zip" {
		t.Errorf("the mimetype is %q, want application/epub+zip", content)
	}
}

// TestContainerPointsAtThePackageDocument pins the reader's entry point into the book.
func TestContainerPointsAtThePackageDocument(t *testing.T) {
	reader := open(t, write(t, testBook()))

	container := member(t, reader, "META-INF/container.xml")
	if !strings.Contains(container, `full-path="OEBPS/content.opf"`) {
		t.Fatalf("the container does not point at OEBPS/content.opf:\n%s", container)
	}

	// The file it names must be there, or the pointer is a dead end.
	member(t, reader, "OEBPS/content.opf")
}

// TestTheSpineCoversEveryChapter pins the reading order.
//
// The manifest and the spine are built from one list precisely so they cannot drift;
// this asserts the result. A spine that skips a chapter is a book that silently loses
// one, with nothing in the file to say so.
func TestTheSpineCoversEveryChapter(t *testing.T) {
	reader := open(t, write(t, testBook()))
	pkg := member(t, reader, "OEBPS/content.opf")

	for _, idref := range []string{"chapter-1", "chapter-2"} {
		if !strings.Contains(pkg, `idref="`+idref+`"`) {
			t.Errorf("the spine does not name %s", idref)
		}
	}
	if count := strings.Count(pkg, "<itemref"); count != 2 {
		t.Errorf("the spine has %d items, want 2:\n%s", count, pkg)
	}

	member(t, reader, "OEBPS/chapter-0001.xhtml")
	member(t, reader, "OEBPS/chapter-0002.xhtml")
}

// TestMetadataCarriesTheBookIdentity pins the fields a library keys on.
func TestMetadataCarriesTheBookIdentity(t *testing.T) {
	reader := open(t, write(t, testBook()))
	pkg := member(t, reader, "OEBPS/content.opf")

	for _, want := range []string{
		`<dc:title>The Po-33 Book</dc:title>`,
		`<dc:language>en</dc:language>`,
		`<dc:creator>Ada Lovelace</dc:creator>`,
		`<dc:identifier id="bookid">urn:uuid:1a2b3c4d-0000-4000-8000-000000000000</dc:identifier>`,
	} {
		if !strings.Contains(pkg, want) {
			t.Errorf("the package document is missing %s:\n%s", want, pkg)
		}
	}

	// An absent author is OMITTED rather than written empty: an empty dc:creator is a
	// creator whose name is the empty string.
	book := testBook()
	book.Author = ""
	pkg = member(t, open(t, write(t, book)), "OEBPS/content.opf")
	if strings.Contains(pkg, "<dc:creator>") {
		t.Errorf("an empty author should be omitted, got:\n%s", pkg)
	}
}

// TestEveryContentDocumentIsWellFormedXML is the assertion that matters most.
//
// An EPUB content document is parsed as XML, not as HTML: an unclosed tag is a fatal
// parse error there, and the symptom is a book a reader refuses to open. Parsing every
// document makes "it is an EPUB" a fact rather than a hope.
func TestEveryContentDocumentIsWellFormedXML(t *testing.T) {
	book := testBook()
	// A fragment as a renderer actually emits it: void elements unclosed.
	book.Chapters[0].XHTML = epub.ToXHTML("<p>First line<br>Second line</p><hr><p><img src=\"fig.png\" alt=\"a figure\"></p>")
	book.Chapters[1].XHTML = epub.ToXHTML(book.Chapters[1].XHTML)

	reader := open(t, write(t, book))

	for _, name := range []string{
		"META-INF/container.xml",
		"OEBPS/content.opf",
		"OEBPS/nav.xhtml",
		"OEBPS/chapter-0001.xhtml",
		"OEBPS/chapter-0002.xhtml",
	} {
		content := member(t, reader, name)

		decoder := xml.NewDecoder(strings.NewReader(content))
		for {
			_, err := decoder.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s is not well-formed XML: %v\n%s", name, err, content)
			}
		}
	}
}

// TestTextIsEscaped pins escaping on the metadata and the headings.
//
// Prose routinely carries `&`, `<` and `>`; an unescaped `&` is an XML parse error, and
// a title with a stray `<` makes the whole package document unreadable.
func TestTextIsEscaped(t *testing.T) {
	book := testBook()
	book.Title = "Bread & Butter <Vol. 1>"
	book.Chapters[0].Title = "One & <Two>"

	reader := open(t, write(t, book))
	pkg := member(t, reader, "OEBPS/content.opf")

	if !strings.Contains(pkg, "<dc:title>Bread &amp; Butter &lt;Vol. 1&gt;</dc:title>") {
		t.Errorf("the title is not escaped:\n%s", pkg)
	}

	chapter := member(t, reader, "OEBPS/chapter-0001.xhtml")
	if !strings.Contains(chapter, "One &amp; &lt;Two&gt;") {
		t.Errorf("the heading is not escaped:\n%s", chapter)
	}
}

// TestTheExportIsDeterministic pins reproducibility.
//
// Two exports of the same book must be byte-identical, or an author cannot tell "the
// book changed" from "the export changed". Go's archive/zip stamps the current time by
// default, so this fails the moment the fixed timestamp is dropped.
func TestTheExportIsDeterministic(t *testing.T) {
	first := write(t, testBook())
	second := write(t, testBook())

	if !bytes.Equal(first, second) {
		t.Fatalf("two exports of the same book differ (%d vs %d bytes)", len(first), len(second))
	}
}

// TestAnUntitledChapterGetsANumber pins the heading fallback.
func TestAnUntitledChapterGetsANumber(t *testing.T) {
	reader := open(t, write(t, testBook()))

	chapter := member(t, reader, "OEBPS/chapter-0002.xhtml")
	if !strings.Contains(chapter, "<h1>Chapter 2</h1>") {
		t.Errorf("an untitled chapter should be headed by its number:\n%s", chapter)
	}

	nav := member(t, reader, "OEBPS/nav.xhtml")
	if !strings.Contains(nav, "<a href=\"chapter-0002.xhtml\">Chapter 2</a>") {
		t.Errorf("the table of contents should name the chapter by its number:\n%s", nav)
	}
}

// TestAnIncompleteBookIsRefused pins the validation.
//
// Each of these would otherwise produce a structurally valid archive no reader can use:
// a book with no title, no identity (every export looks like a new book to a library)
// or no prose.
func TestAnIncompleteBookIsRefused(t *testing.T) {
	cases := map[string]func(*epub.Book){
		"no title":      func(b *epub.Book) { b.Title = "  " },
		"no identifier": func(b *epub.Book) { b.Identifier = "" },
		"no language":   func(b *epub.Book) { b.Language = "" },
		"no chapters":   func(b *epub.Book) { b.Chapters = nil },
	}

	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			book := testBook()
			mutate(&book)

			var buffer bytes.Buffer
			if err := epub.Write(&buffer, book); err == nil {
				t.Fatalf("Write accepted a book with %s", name)
			}
		})
	}
}

// TestToXHTMLClosesVoidElements pins the transform, including what it must NOT touch.
func TestToXHTMLClosesVoidElements(t *testing.T) {
	cases := map[string]string{
		"<br>":                         "<br/>",
		"<p>a<br>b</p>":                "<p>a<br/>b</p>",
		`<img src="x.png" alt="y">`:    `<img src="x.png" alt="y"/>`,
		"<hr>":                         "<hr/>",
		"<br/>":                        "<br/>",
		`<img src="a>b.png">`:          `<img src="a>b.png"/>`,
		"<b>bold</b>":                  "<b>bold</b>",
		"<p>no void elements here</p>": "<p>no void elements here</p>",
		"<p>a > b</p>":                 "<p>a > b</p>",
	}

	for input, want := range cases {
		if got := epub.ToXHTML(input); got != want {
			t.Errorf("ToXHTML(%q) = %q, want %q", input, got, want)
		}
	}
}

// TestAnImageNameCannotEscapeTheArchive pins the archive-name guard.
//
// The name decides where the file lands inside the archive. A name carrying a
// separator would put the file outside the images directory, and a traversal would put
// it anywhere at all — so the name is reduced to its base, and a name that reduces to
// nothing is refused.
func TestAnImageNameCannotEscapeTheArchive(t *testing.T) {
	book := testBook()
	book.Chapters[0].XHTML = `<p><img src="fig.png"/></p>`
	book.Chapters[0].Images = []epub.Image{
		{Source: "fig.png", Name: "../../escape.png", MediaType: "image/png", Data: []byte("PNG")},
	}

	reader := open(t, write(t, book))

	// The file landed inside the images directory, under its base name.
	assert := t
	member(t, reader, "OEBPS/escape.png")

	for _, file := range reader.File {
		if file.Name == "OEBPS/../../escape.png" {
			assert.Fatalf("the image escaped the archive: %s", file.Name)
		}
	}
}

// TestAnImageIsDeclaredInTheManifest pins the manifest entry.
//
// A file in the archive that the manifest does not name is a file the reader has no
// reason to look at, and an image the manifest does not declare may be dropped by a
// strict reader.
func TestAnImageIsDeclaredInTheManifest(t *testing.T) {
	book := testBook()
	book.Chapters[0].XHTML = `<p><img src="fig.png"/></p>`
	book.Chapters[0].Images = []epub.Image{
		{Source: "fig.png", Name: "fig.png", MediaType: "image/png", Data: []byte("PNG")},
	}

	reader := open(t, write(t, book))

	pkg := member(t, reader, "OEBPS/content.opf")
	if !strings.Contains(pkg, `href="fig.png"`) {
		t.Errorf("the manifest does not declare the image:\n%s", pkg)
	}
	if !strings.Contains(pkg, `media-type="image/png"`) {
		t.Errorf("the manifest does not declare the image's type:\n%s", pkg)
	}

	// The bytes are in the archive.
	if content := member(t, reader, "OEBPS/fig.png"); content != "PNG" {
		t.Errorf("the image's bytes are %q, want PNG", content)
	}
}

// TestTheSameImageInTwoChaptersIsWrittenOnce pins the deduplication.
//
// A cover or a recurring figure is referenced from more than one chapter, and writing
// it twice would carry the same bytes twice under two names.
func TestTheSameImageInTwoChaptersIsWrittenOnce(t *testing.T) {
	book := testBook()
	for index := range book.Chapters {
		book.Chapters[index].XHTML = `<p><img src="fig.png"/></p>`
		book.Chapters[index].Images = []epub.Image{
			{Source: "fig.png", Name: "fig.png", MediaType: "image/png", Data: []byte("PNG")},
		}
	}

	reader := open(t, write(t, book))

	count := 0
	for _, file := range reader.File {
		if file.Name == "OEBPS/fig.png" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("the image is in the archive %d times, want 1", count)
	}

	// And the manifest declares it once.
	pkg := member(t, reader, "OEBPS/content.opf")
	if declared := strings.Count(pkg, `href="fig.png"`); declared != 1 {
		t.Errorf("the manifest declares the image %d times, want 1:\n%s", declared, pkg)
	}
}
