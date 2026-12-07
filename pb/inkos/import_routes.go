package inkos

import (
	"bytes"
	"net/http"
	"path/filepath"
	"strings"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/internal/guard"
	"github.com/incurl/riff/pb/inkos/core/epub"
	"github.com/incurl/riff/pb/inkos/core/fsatomic"
)

// maxManuscriptBytes bounds an imported archive.
//
// # Why a manuscript gets its own ceiling
//
// The import reads the whole archive into memory to open it as a zip, so the
// ceiling is a memory bound, not a policy about how long a book may be. 64 MiB is
// far more than a manuscript needs (a million words of plain text is about 6 MiB,
// and the archive is compressed on top of that) and far less than what would
// matter on a 256 MB instance.
const maxManuscriptBytes = 64 << 20

// importBookHandler imports an EPUB's chapters into a book.
//
// # Why an import rather than a converter endpoint
//
// The reconstruction, the export and every later stage read the book's CHAPTERS.
// An author who already has an EPUB therefore needs those chapters turned into the
// book's own files — after which everything else works unchanged, and the
// manuscript can be diffed, edited and re-exported like any other book.
//
// The chapters are written in ONE atomic commit, so a failed import leaves the book
// exactly as it was rather than half-imported.
func (m *Module) importBookHandler(e *core.RequestEvent) error {
	owner, err := requireOwner(e)
	if err != nil {
		return err
	}

	record, err := m.loadOwnedBook(e, owner.Id, pathParam(e, "bookID"))
	if err != nil {
		return err
	}

	// An import is not a merge. Overwriting prose the author already has would be
	// data loss reported as success, so a book with chapters refuses — and says so,
	// because "the archive could not be read" and "the book is not empty" are
	// different problems with different fixes.
	existing, readErr := m.readChapters(record.Id)
	if readErr != nil {
		return e.InternalServerError("could not read the book's chapters", readErr)
	}

	if len(existing) > 0 {
		return e.BadRequestError("the book already has chapters, so it cannot be imported into", nil)
	}

	payload, bodyErr := guard.ReadBody(e.Request, maxManuscriptBytes)
	if bodyErr != nil {
		return e.BadRequestError("the archive could not be read", bodyErr)
	}

	if len(payload) == 0 {
		return e.BadRequestError("the request carried no archive", nil)
	}

	chapters, parseErr := epub.Read(bytes.NewReader(payload), int64(len(payload)))
	if parseErr != nil {
		return e.BadRequestError("the archive could not be read as an EPUB", parseErr)
	}

	if writeErr := m.writeImportedChapters(record.Id, chapters); writeErr != nil {
		return e.InternalServerError("could not write the imported chapters", writeErr)
	}

	titles := make([]string, 0, len(chapters))
	for _, chapter := range chapters {
		titles = append(titles, chapter.Title)
	}

	return e.JSON(http.StatusCreated, map[string]any{
		"book_id":  record.Id,
		"chapters": len(chapters),
		"titles":   titles,
	})
}

// writeImportedChapters writes every chapter in one atomic commit.
//
// # Why one commit
//
// A book half-imported is worse than a book not imported at all: the author cannot
// tell which chapters arrived, and re-importing is refused because the book "already
// has chapters". One commit makes the import all-or-nothing.
func (m *Module) writeImportedChapters(bookID string, chapters []epub.ChapterText) error {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return err
	}

	writes := make([]fsatomic.Write, 0, len(chapters))

	for index, chapter := range chapters {
		// The chapter NUMBER is its position in the book: the file name is the
		// reading order, so a gap would be read as a missing chapter.
		number := index + 1

		body := chapter.Text
		if chapter.Title != "" {
			// The reader leaves a document's heading in its text (a chapter file whose
			// prose opens with `# Title` is this module's own layout), so the heading
			// becomes the opening line rather than being ADDED to it — otherwise every
			// imported chapter would show its title twice.
			body = "# " + chapter.Title + "\n\n" + dropOpeningLine(body, chapter.Title)
		}

		writes = append(writes, fsatomic.Write{
			Path: filepath.Join(chaptersDir, chapterFileName(number)),
			Data: []byte(body),
		})
	}

	if len(writes) == 0 {
		return pkgerrors.New("inkos: the archive held no chapters to write")
	}

	return fsatomic.Commit(directory, writes, nil)
}

// dropOpeningLine removes a leading line that repeats the chapter's title.
//
// # Why this is a comparison, not a position
//
// The reader derives the title FROM the text, so the first paragraph usually is the
// title — but only when the document had a heading. A chapter that opens with prose
// must keep that prose, and a title that merely happens to appear first in a
// document with no heading would be lost if this dropped the first line blindly.
func dropOpeningLine(text, title string) string {
	opening, rest, found := strings.Cut(text, "\n")

	if !found {
		if strings.TrimSpace(opening) == strings.TrimSpace(title) {
			return ""
		}

		return text
	}

	if strings.TrimSpace(opening) != strings.TrimSpace(title) {
		return text
	}

	return strings.TrimLeft(rest, "\n")
}
