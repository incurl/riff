package epub

import (
	"archive/zip"
	"io"
	"path"
	"strings"

	pkgerrors "github.com/pkg/errors"
)

// ChapterText is one chapter read out of an EPUB.
//
// It is TEXT, not XHTML: the import path's use for it is a manuscript the
// reconstruction can cite, and a citation is a quotation from prose. Keeping the
// markup would make every quote a question about tags.
type ChapterText struct {
	// Title is the chapter's heading, when the document had one.
	Title string
	// Text is the chapter's prose, paragraphs separated by blank lines.
	Text string
}

// maxDocumentBytes bounds one member the reader will decompress.
//
// # Why a ceiling, and why this one
//
// A zip member declares its own uncompressed size, and a hostile archive declares
// a small one while expanding to gigabytes — the decompression bomb. The reader is
// reachable from an upload, so the ceiling is enforced against what is actually
// read rather than against the header. A chapter over 8 MiB is not a chapter.
const maxDocumentBytes = 8 << 20

// Read extracts an EPUB's chapters in reading order.
//
// # The reading order is the SPINE, not the file names
//
// An EPUB's manifest and spine are the book's own statement of what its chapters
// are and what order they come in, and they are not required to agree with the
// file names: `ch001.xhtml` may be chapter nine. So the reader walks the spine and
// resolves each item through the manifest, which is the only ordering that matches
// what a reader of the book would see.
//
// # A document that will not open is SKIPPED, not fatal
//
// One unreadable chapter is a hole; refusing the whole manuscript costs the author
// their book. The same rule the export applies to an unreadable image.
func Read(archive io.ReaderAt, size int64) ([]ChapterText, error) {
	reader, err := zip.NewReader(archive, size)
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/epub: the archive is not readable")
	}

	opfPath, err := readContainerPath(reader)
	if err != nil {
		return nil, err
	}

	opf, err := readMember(reader, opfPath)
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/epub: the package document is missing")
	}

	spine, err := spineDocuments(opf)
	if err != nil {
		return nil, err
	}

	// Hrefs are relative to the OPF's own directory, which is not always the root:
	// a flattened archive puts them under `OEBPS/`.
	base := path.Dir(opfPath)

	chapters := make([]ChapterText, 0, len(spine))

	for _, href := range spine {
		document, readErr := readMember(reader, path.Join(base, href))
		if readErr != nil {
			continue
		}

		text := DocumentText(document)
		if strings.TrimSpace(text) == "" {
			// A spine item with no prose is a cover, a title page or a nav document
			// that happened to be declared. It is not a chapter with empty prose.
			continue
		}

		chapters = append(chapters, ChapterText{Title: DocumentTitle(document, text), Text: text})
	}

	if len(chapters) == 0 {
		return nil, pkgerrors.New("inkos/epub: the archive holds no readable chapters")
	}

	return chapters, nil
}
