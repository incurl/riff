// Package epub writes an EPUB 3 book from a book's chapters, and reads one back.
//
// # It is pure, and it is deterministic
//
// No model is involved: this is the export capability, and it is the one skill of
// InkOS's set that is a TRANSFORM rather than a method — prose in, a book file out.
// Being deterministic matters more than it sounds: two exports of the same book must
// produce the same bytes, or an author cannot tell "the book changed" from "the export
// changed", and `git diff` on a build artifact becomes noise.
//
// That is why every zip entry carries a FIXED modification time. Go's archive/zip
// stamps the current time by default, so the same book would produce a different file
// on every run.
//
// # The one format rule that is easy to get wrong
//
// `mimetype` must be the FIRST entry in the archive and it must be STORED, not
// deflated. Readers use it to recognise an EPUB before they parse anything; a
// compressed or later entry makes the file a zip that some readers refuse. This is
// asserted by a test rather than left to a comment.
package epub

import (
	"archive/zip"
	"fmt"
	"io"
	"strings"
	"time"

	pkgerrors "github.com/pkg/errors"
)

// The constants the format requires.
const (
	// mimetypeContent is the media type that identifies an EPUB.
	mimetypeContent = "application/epub+zip"
	// mimetypeEntry is the archive member name, which must be exact.
	mimetypeEntry = "mimetype"
	// containerPath is where a reader looks for the OPF.
	containerPath = "META-INF/container.xml"
	// contentDir holds the book's own files.
	contentDir = "OEBPS"
)

// fixedModTime is the timestamp every entry carries.
//
// A fixed, early, UTC time keeps the archive byte-identical between runs. The exact
// instant is meaningless; that it does not move is the whole point.
var fixedModTime = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// Chapter is one chapter to export.
type Chapter struct {
	// Number is the chapter number, used for ordering and the file name.
	Number int
	// Title is the chapter's heading. An empty title falls back to "Chapter N".
	Title string
	// XHTML is the chapter's body as XHTML: a FRAGMENT, escaped by whoever rendered
	// it. Callers rendering Markdown must self-close the HTML void elements — see
	// ToXHTML.
	XHTML string
	// Images are the files the chapter's images point at.
	//
	// The chapter's XHTML refers to an image by a path the reader cannot resolve: a
	// reader opens the archive, not the folder the book was written in. Each Image
	// therefore carries the bytes to put IN the archive, and the writer rewrites the
	// reference to point at the copy.
	//
	// An image the caller could not read is simply absent, and its reference is left
	// alone: a broken image in a book is a blemish, while a failed export is not a
	// book.
	Images []Image
}

// Image is one file to embed, and the reference that points at it.
type Image struct {
	// Source is the path as the prose writes it, and the key a reference is matched
	// by. It is what the writer looks for in the XHTML.
	Source string
	// Name is the file's name inside the archive, and what the reference is rewritten
	// to.
	Name string
	// MediaType is the file's media type, which the manifest must declare.
	MediaType string
	// Data is the file's bytes.
	Data []byte
}

// Book is what gets exported.
type Book struct {
	// Title, Language and Identifier are the OPF's required metadata.
	Title    string
	Language string
	// Identifier must be stable across exports of the same book: a reader keys a
	// library entry on it, so a fresh UUID per export would look like a new book.
	Identifier string
	// Author is optional, and omitted from the metadata when empty.
	Author string
	// Chapters are written in this order.
	Chapters []Chapter
}

// validate reports whether a book can be written at all.
func (b Book) validate() error {
	if strings.TrimSpace(b.Title) == "" {
		return pkgerrors.New("inkos/epub: a title is required")
	}
	if strings.TrimSpace(b.Identifier) == "" {
		return pkgerrors.New("inkos/epub: an identifier is required: a reader keys its library on it")
	}
	if strings.TrimSpace(b.Language) == "" {
		return pkgerrors.New("inkos/epub: a language is required")
	}
	if len(b.Chapters) == 0 {
		return pkgerrors.New("inkos/epub: a book needs at least one chapter")
	}

	return nil
}

// Write writes the book as an EPUB to w.
func Write(destination io.Writer, book Book) error {
	if err := book.validate(); err != nil {
		return err
	}

	archive := zip.NewWriter(destination)

	// 1. The mimetype entry: FIRST, and STORED.
	stored := &zip.FileHeader{Name: mimetypeEntry, Method: zip.Store, Modified: fixedModTime}
	stored.SetMode(0o644)

	mimetypeWriter, err := archive.CreateHeader(stored)
	if err != nil {
		return pkgerrors.Wrap(err, "inkos/epub: could not write the mimetype entry")
	}
	if _, err := io.WriteString(mimetypeWriter, mimetypeContent); err != nil {
		return pkgerrors.Wrap(err, "inkos/epub: could not write the mimetype")
	}

	// 2. Everything else, in a fixed order so the archive is reproducible.
	entries := []struct {
		name    string
		content string
	}{
		{containerPath, containerXML()},
		{contentDir + "/content.opf", book.contentOPF()},
		{contentDir + "/nav.xhtml", book.navXHTML()},
		{contentDir + "/style.css", bookStylesheet},
	}

	for index, chapter := range book.Chapters {
		entries = append(entries, struct {
			name    string
			content string
		}{
			name:    fmt.Sprintf("%s/%s", contentDir, chapterFileName(index, chapter.Number)),
			content: book.chapterXHTML(index, chapter),
		})
	}

	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate, Modified: fixedModTime}
		header.SetMode(0o644)

		writer, createErr := archive.CreateHeader(header)
		if createErr != nil {
			return pkgerrors.Wrapf(createErr, "inkos/epub: could not write %s", entry.name)
		}
		if _, writeErr := io.WriteString(writer, entry.content); writeErr != nil {
			return pkgerrors.Wrapf(writeErr, "inkos/epub: could not write %s", entry.name)
		}
	}

	// The images go in AFTER the documents, so an image's member name is known before
	// the document that references it is rendered.
	for _, image := range book.Images() {
		header := &zip.FileHeader{Name: image.archivePath(), Method: zip.Deflate, Modified: fixedModTime}
		header.SetMode(0o644)

		writer, createErr := archive.CreateHeader(header)
		if createErr != nil {
			return pkgerrors.Wrapf(createErr, "inkos/epub: could not write the image %s", image.Name)
		}
		if _, writeErr := writer.Write(image.Data); writeErr != nil {
			return pkgerrors.Wrapf(writeErr, "inkos/epub: could not write the image %s", image.Name)
		}
	}

	if err := archive.Close(); err != nil {
		return pkgerrors.Wrap(err, "inkos/epub: could not finish the archive")
	}

	return nil
}

// chapterFileName renders a chapter's member name.
//
// Four-digit padding matches the chapter files on disk (`chapters/0001.md`), so the
// export and the workspace read the same way round.
func chapterFileName(index, number int) string {
	if number < 1 {
		number = index + 1
	}

	return fmt.Sprintf("chapter-%04d.xhtml", number)
}

// chapterID renders the manifest id for a chapter.
func chapterID(index int) string { return fmt.Sprintf("chapter-%d", index+1) }
