package epub_test

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	"github.com/incurl/riff/pb/inkos/core/epub"
)

// TestRead_ARoundTrip pins the reader against the WRITER.
//
// # Why a round trip rather than a fixture
//
// A fixture pins the reader to whatever archive happened to be checked in, and it
// goes stale the moment the writer changes: the two halves of one format would
// drift apart with a green suite. The writer is deterministic by design, so
// writing the book and reading it back is a test of the CONTRACT both halves
// implement.
func TestRead_ARoundTrip(t *testing.T) {
	payload := write(t, testBook())

	chapters, err := epub.Read(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if len(chapters) != 2 {
		t.Fatalf("expected 2 chapters, got %d: %+v", len(chapters), chapters)
	}

	if chapters[0].Title != "The First Movement" {
		t.Errorf("chapter 1 title = %q, want %q", chapters[0].Title, "The First Movement")
	}
	if !strings.Contains(chapters[0].Text, "It begins.") {
		t.Errorf("chapter 1 must carry its prose; got %q", chapters[0].Text)
	}

	// The writer falls back to "Chapter N" for an untitled chapter, and the reader
	// reads it back from the heading rather than inventing one.
	if chapters[1].Title != "Chapter 2" {
		t.Errorf("chapter 2 title = %q, want %q", chapters[1].Title, "Chapter 2")
	}
	if !strings.Contains(chapters[1].Text, "And continues.") {
		t.Errorf("chapter 2 must carry its prose; got %q", chapters[1].Text)
	}

	// The head is not prose. A `<title>` read as text would put the book's title at
	// the top of every chapter.
	if strings.Contains(chapters[1].Text, "stylesheet") {
		t.Errorf("the document head must not be imported as prose; got %q", chapters[1].Text)
	}
}

// TestRead_EntitiesAndParagraphs pins the text extraction.
func TestRead_EntitiesAndParagraphs(t *testing.T) {
	book := epub.Book{
		Title:      "Entities",
		Language:   "en",
		Identifier: "urn:uuid:entities",
		Chapters: []epub.Chapter{{
			Number: 1,
			Title:  "Fish & Chips",
			XHTML:  "<p>Fish &amp; chips.</p><p>A second <em>emphasised</em> paragraph.</p>",
		}},
	}

	payload := write(t, book)

	chapters, err := epub.Read(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	if len(chapters) != 1 {
		t.Fatalf("expected 1 chapter, got %d", len(chapters))
	}

	if chapters[0].Title != "Fish & Chips" {
		t.Errorf("title = %q, want the DECODED %q", chapters[0].Title, "Fish & Chips")
	}

	if !strings.Contains(chapters[0].Text, "Fish & chips.") {
		t.Errorf("entities must be decoded; got %q", chapters[0].Text)
	}

	// Two paragraphs must stay two: joining them would produce a quotation spanning
	// a seam the author never wrote.
	if !strings.Contains(chapters[0].Text, "\n\n") {
		t.Errorf("paragraphs must be separated by a blank line; got %q", chapters[0].Text)
	}

	// An INLINE tag must not break the line, or every emphasised word becomes its
	// own paragraph.
	if !strings.Contains(chapters[0].Text, "A second emphasised paragraph.") {
		t.Errorf("an inline tag must not split its paragraph; got %q", chapters[0].Text)
	}
}

// TestRead_AMissingContainerIsRefused pins the not-an-EPUB answer.
func TestRead_AMissingContainerIsRefused(t *testing.T) {
	// A zip that is not an EPUB: a valid archive with no container.xml.
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)

	entry, err := archive.Create("hello.txt")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, writeErr := entry.Write([]byte("not a book")); writeErr != nil {
		t.Fatalf("Write: %v", writeErr)
	}
	if closeErr := archive.Close(); closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}

	payload := buffer.Bytes()

	_, readErr := epub.Read(bytes.NewReader(payload), int64(len(payload)))
	if readErr == nil {
		t.Fatal("a zip without META-INF/container.xml must be refused")
	}

	if !strings.Contains(readErr.Error(), "META-INF/container.xml") {
		t.Errorf("the error must name what is missing; got %v", readErr)
	}
}

// TestRead_GarbageIsRefused pins the not-a-zip answer.
func TestRead_GarbageIsRefused(t *testing.T) {
	payload := []byte("this is not an archive")

	if _, err := epub.Read(bytes.NewReader(payload), int64(len(payload))); err == nil {
		t.Fatal("garbage must be refused")
	}
}
