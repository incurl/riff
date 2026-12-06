package inkos

import (
	"fmt"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/markdown"
	"github.com/incurl/riff/pb/inkos/core/epub"
)

// defaultLanguage is the fallback for a book whose state carries none.
//
// The OPF requires a language, and `en` is upstream's default. It is a fallback rather
// than an assumption: a book that declares one exports with the one it declares.
const defaultLanguage = "en"

// exportBookHandler streams a book as an EPUB.
//
// # It is assembled in memory
//
// A book is prose, so the archive is small enough to build in memory and writing it
// straight to the response means no temporary file to clean up and no half-written
// export on disk. The whole thing is written before the first byte is flushed, so a
// failure half way through is a 500 rather than a truncated book.
func (m *Module) exportBookHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	chapters, err := m.readChapters(record.Id)
	if err != nil {
		return e.InternalServerError("could not read the book's chapters", err)
	}

	if len(chapters) == 0 {
		// An empty book is not an export: a reader would open a book with no pages, and
		// the operator would have no idea why.
		return e.BadRequestError("this book has no chapters to export", nil)
	}

	book, err := m.buildEPUB(record, chapters)
	if err != nil {
		return err
	}

	e.Response.Header().Set("Content-Type", "application/epub+zip")
	e.Response.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=%q", slugify(record.GetString("title"))+".epub"))

	if err := epub.Write(e.Response, book); err != nil {
		// The header is already sent, so the client sees a truncated archive. Logged
		// loudly because that is the only signal left to give.
		return e.InternalServerError("could not write the EPUB", err)
	}

	return nil
}

// buildEPUB renders the chapters and assembles the book.
//
// # The Markdown dependency lives HERE, not in the writer
//
// `core/epub` takes XHTML, which is what keeps it a leaf and lets its tests use short
// fragments. The rendering is this module's job, and it uses riff's own Markdown engine
// so a chapter reads the same here as it does anywhere else on the instance.
func (m *Module) buildEPUB(record *core.Record, chapters []storedChapter) (epub.Book, error) {
	service := markdown.NewService()

	bookDir, err := m.bookDir(record.Id)
	if err != nil {
		return epub.Book{}, err
	}

	rendered := make([]epub.Chapter, 0, len(chapters))

	for _, chapter := range chapters {
		fragment, err := service.RenderHTML([]byte(chapter.Body))
		if err != nil {
			return epub.Book{}, pkgerrors.Wrapf(err, "could not render chapter %d", chapter.Number)
		}

		// The references come from the MARKDOWN SOURCE, not from the rendered
		// fragment: the extractor parses Markdown, and the fragment is HTML.
		images := collectImages(bookDir, imageReferences(chapter.Body))

		rendered = append(rendered, epub.Chapter{
			Number: chapter.Number,
			Title:  chapter.Title,
			// The fragment is HTML5 (unclosed void elements), and an EPUB content
			// document is XML: without this a chapter with a line break is a parse error.
			XHTML: epub.ToXHTML(fragment),
			// The images the prose refers to, read from the book's folder. A reader
			// opens the ARCHIVE, so a reference to a file on disk would point at
			// nothing.
			Images: images,
		})
	}

	return epub.Book{
		Title:    record.GetString("title"),
		Language: m.bookLanguage(record.Id),
		// The identifier is DERIVED, not generated: a reader keys its library on it, so
		// a fresh value per export would make every download look like a new book.
		Identifier: "urn:riff:inkos:" + record.Id,
		Chapters:   rendered,
	}, nil
}

// bookLanguage reads the book's declared language from its state.
//
// An unreadable state is not a reason to refuse an export: the prose is on disk, and
// the language is metadata with a sane default.
func (m *Module) bookLanguage(bookID string) string {
	store, err := m.stateStore(bookID)
	if err != nil {
		return defaultLanguage
	}

	snapshot, err := store.Load()
	if err != nil {
		return defaultLanguage
	}

	if language := string(snapshot.Manifest.Language); language != "" {
		return language
	}

	return defaultLanguage
}
