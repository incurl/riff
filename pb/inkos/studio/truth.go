package inkos

import (
	"os"
	"path/filepath"
	"strings"
)

// # The truth-file listing
//
// Studio's truth view lists the files under a book's `story/` folder so an author
// can read them. This port serves that listing, with every entry marked READ-ONLY.
//
// # Why every file is read-only here
//
// Upstream lets the view edit a file and PUT it back. This port's one rule is that
// the JSON is authoritative and the ONLY mutation path is `/delta`: a handler that
// wrote `current_state.json` directly would bypass the reducer, skip the snapshot
// that makes a chapter rollback possible, and leave the Markdown projections stale
// beside it. So the control is refused rather than half-offered — a truth file the
// SPA believes it may edit and the server silently ignores is worse than one it
// knows it may not.

// truthReadOnlyReason is the MACHINE-READABLE token the SPA branches on.
//
// It is not prose: the client checks it to decide whether to render an editor, so a
// reworded sentence would silently change behaviour.
const truthReadOnlyReason = "delta-only"

// truthPreviewBytes bounds the preview Studio renders in its file list.
const truthPreviewBytes = 200

// studioTruthFile is one entry of Studio's truth listing.
type studioTruthFile struct {
	Name           string `json:"name"`
	Size           int    `json:"size"`
	Preview        string `json:"preview"`
	ReadOnly       bool   `json:"readonly"`
	ReadOnlyReason string `json:"readonlyReason"`
}

// listTruthFiles reads the truth files under a book's `story/` folder.
//
// # What is listed, and what is deliberately not
//
// The listing walks the JSON truth and the derived projections that live beside it.
// It does NOT walk `story/snapshots/`: a snapshot is a rollback point, not current
// truth, and an author who edited one by hand would corrupt the rollback history.
//
// A missing `story/` directory is an empty list rather than an error: a book whose
// state has never been written has no truth files yet, which is a normal state for a
// freshly registered book.
func listTruthFiles(bookDir string) ([]studioTruthFile, error) {
	storyDir := filepath.Join(bookDir, "story")

	files := make([]studioTruthFile, 0, 8)

	// The JSON truth and the Markdown projections live flat in `story/`; the
	// snapshots live in a subdirectory this listing skips by walking one level only.
	entries, err := os.ReadDir(storyDir)
	if err != nil {
		if os.IsNotExist(err) {
			return files, nil
		}

		return nil, err
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		name := entry.Name()
		if !isTruthFileName(name) {
			continue
		}

		content, readErr := os.ReadFile(filepath.Join(storyDir, name))
		if readErr != nil {
			// A file that cannot be read is SKIPPED rather than failing the whole
			// listing: one unreadable file must not hide every other one.
			continue
		}

		files = append(files, studioTruthFile{
			Name:           name,
			Size:           len(content),
			Preview:        truthPreview(string(content)),
			ReadOnly:       true,
			ReadOnlyReason: truthReadOnlyReason,
		})
	}

	return files, nil
}

// isTruthFileName reports whether a file belongs in the truth listing.
func isTruthFileName(name string) bool {
	switch {
	case strings.HasSuffix(name, ".json"):
		return true
	case strings.HasSuffix(name, ".md"):
		return true
	default:
		return false
	}
}

// truthPreview truncates a file's content for the listing.
//
// The cut is by BYTES of a possibly multi-byte string, so it is taken on a rune
// boundary: this module writes Chinese books, and a preview ending mid-rune would be
// invalid UTF-8 in the JSON response.
func truthPreview(content string) string {
	if len(content) <= truthPreviewBytes {
		return content
	}

	cut := truthPreviewBytes
	for cut > 0 && !isRuneStart(content[cut]) {
		cut--
	}

	return content[:cut]
}

// isRuneStart reports whether a byte begins a UTF-8 rune.
func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }
