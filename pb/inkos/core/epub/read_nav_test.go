package epub_test

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	"github.com/incurl/riff/pb/inkos/core/epub"
)

// buildMinimalEPUB assembles an archive with a controlled package document, so a
// test can express a layout the writer never produces.
//
// # Why this is needed
//
// The writer's own spine holds only chapters, so a round trip cannot express "a
// third-party EPUB that put its nav document in the spine" — which is exactly the
// shape the reader has to survive.
func buildMinimalEPUB(t *testing.T, opf string, documents map[string]string) []byte {
	t.Helper()

	return buildMinimalEPUBAt(t, "OEBPS/content.opf", opf, documents)
}

// TestRead_TheNavIsNotAChapter pins the table-of-contents skip.
//
// # Why the spine alone is not enough
//
// An EPUB 3 package usually keeps its nav OUT of the spine, and nothing forbids
// putting it in. When it is in, a reader that walks the spine blindly imports the
// table of contents as a chapter made of chapter titles — prose the author never
// wrote, at the top of every book.
func TestRead_TheNavIsNotAChapter(t *testing.T) {
	const opf = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="bookid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>T</dc:title><dc:language>en</dc:language><dc:identifier id="bookid">x</dc:identifier></metadata>
  <manifest>
    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
    <item id="c1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine>
    <itemref idref="nav"/>
    <itemref idref="c1"/>
  </spine>
</package>`

	payload := buildMinimalEPUB(t, opf, map[string]string{
		"OEBPS/nav.xhtml": `<html><body><nav><ol><li>Contents That Must Not Import</li></ol></nav></body></html>`,
		"OEBPS/ch1.xhtml": `<html><body><h1>One</h1><p>Real prose.</p></body></html>`,
	})

	chapters, err := epub.Read(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if len(chapters) != 1 {
		t.Fatalf("expected only the chapter, got %d: %+v", len(chapters), chapters)
	}

	if strings.Contains(chapters[0].Text, "Contents That Must Not Import") {
		t.Errorf("the nav document must not import as a chapter; got %q", chapters[0].Text)
	}

	if !strings.Contains(chapters[0].Text, "Real prose.") {
		t.Errorf("the real chapter must import; got %q", chapters[0].Text)
	}
}

// TestRead_AnOPFAtTheRootIsRead pins the base-path derivation.
//
// # Why this is a separate case
//
// `OEBPS/content.opf` is one layout. An archive that puts the package document at
// the ROOT is equally valid, and the hrefs inside it resolve against that root. A
// reader that hardcoded the OEBPS prefix would find the OPF and then fail to find a
// single chapter, which reads as "the book is empty".
func TestRead_AnOPFAtTheRootIsRead(t *testing.T) {
	const opf = `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="bookid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>T</dc:title><dc:language>en</dc:language><dc:identifier id="bookid">x</dc:identifier></metadata>
  <manifest><item id="c1" href="ch1.xhtml" media-type="application/xhtml+xml"/></manifest>
  <spine><itemref idref="c1"/></spine>
</package>`

	payload := buildMinimalEPUBAt(t, "content.opf", opf, map[string]string{
		"ch1.xhtml": `<html><body><h1>Root Layout</h1><p>At the root.</p></body></html>`,
	})

	chapters, err := epub.Read(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if len(chapters) != 1 {
		t.Fatalf("expected 1 chapter, got %d", len(chapters))
	}

	if chapters[0].Title != "Root Layout" {
		t.Errorf("title = %q, want %q", chapters[0].Title, "Root Layout")
	}
	if !strings.Contains(chapters[0].Text, "At the root.") {
		t.Errorf("the prose must import; got %q", chapters[0].Text)
	}
}

// buildMinimalEPUBAt assembles an archive whose package document is at opfPath.
func buildMinimalEPUBAt(t *testing.T, opfPath, opf string, documents map[string]string) []byte {
	t.Helper()

	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)

	write := func(name, content string) {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
		if _, writeErr := entry.Write([]byte(content)); writeErr != nil {
			t.Fatalf("Write %s: %v", name, writeErr)
		}
	}

	write("mimetype", "application/epub+zip")
	write("META-INF/container.xml",
		`<?xml version="1.0"?><container xmlns="urn:oasis:names:tc:opendocument:xmlns:container" version="1.0">`+
			`<rootfiles><rootfile full-path="`+opfPath+`" media-type="application/oebps-package+xml"/></rootfiles></container>`)
	write(opfPath, opf)

	for name, content := range documents {
		write(name, content)
	}

	if err := archive.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	return buffer.Bytes()
}
