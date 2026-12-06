package inkos

import (
	"mime"
	"os"
	"path/filepath"
	"strings"

	"github.com/incurl/riff/markdown"
	"github.com/incurl/riff/pb/inkos/core/epub"
)

// assetsDir is where a book's images live, relative to the book's folder.
//
// It is upstream's layout (`assets/source`, `assets/generated`, `assets/selected`),
// and the export looks in the book's own `assets/` tree plus the chapter's folder.
const assetsDir = "assets"

// imageReference finds the image paths a fragment refers to.
//
// The renderer keeps the `src` as the prose wrote it, so the paths are whatever the
// author wrote — a bare name, or a path relative to the book.
func imageReferences(fragment string) []string {
	service := markdown.NewService()

	extracted, err := service.ExtractAll([]byte(fragment))
	if err != nil {
		return nil
	}

	return extracted.ImageDestinations
}

// resolveImage finds an image file for a reference, inside the book's folder.
//
// # A REFERENCE IS RESOLVED AGAINST THE BOOK, NOT THE CHAPTER
//
// The prose writes `![a figure](fig.png)`, and the figure is somewhere in the book's
// workspace. The chapter's own folder is searched first (a chapter that carries its
// picture), then the book's `assets/` tree.
//
// # A REFERENCE THAT ESCAPES THE BOOK IS REFUSED
//
// The path is joined and then checked to be inside the book folder, because a chapter
// is text an author (or a model) wrote and `../../../etc/passwd` must not read a file
// outside the workspace.
func resolveImage(bookDir, reference string) (string, bool) {
	trimmed := strings.TrimSpace(reference)
	if trimmed == "" {
		return "", false
	}

	// A remote reference is not a file, and an absolute path is not relative to the
	// book.
	if strings.Contains(trimmed, "://") || filepath.IsAbs(trimmed) {
		return "", false
	}

	candidates := []string{
		filepath.Join(chaptersDir, filepath.FromSlash(trimmed)),
		filepath.Join(assetsDir, filepath.FromSlash(trimmed)),
		filepath.Join(assetsDir, "generated", filepath.FromSlash(trimmed)),
		filepath.Join(assetsDir, "source", filepath.FromSlash(trimmed)),
		filepath.FromSlash(trimmed),
	}

	for _, candidate := range candidates {
		resolved := filepath.Join(bookDir, candidate)
		if !withinFolder(bookDir, resolved) {
			continue
		}

		info, err := os.Stat(resolved)
		if err != nil || info.IsDir() {
			continue
		}

		return resolved, true
	}

	return "", false
}

// withinFolder reports whether a path is inside a folder.
//
// The comparison is on the CLEANED paths, so `a/../b` and `a/b` are the same place and
// a traversal cannot escape by spelling itself differently.
func withinFolder(folder, path string) bool {
	cleanFolder := filepath.Clean(folder)
	cleanPath := filepath.Clean(path)

	if cleanPath == cleanFolder {
		return true
	}

	return strings.HasPrefix(cleanPath, cleanFolder+string(os.PathSeparator))
}

// collectImages reads the files a chapter's fragment refers to.
//
// An image that cannot be read is SKIPPED, not an error: a broken picture in a book is
// a blemish, while a failed export is not a book.
func collectImages(bookDir string, references []string) []epub.Image {
	collected := make([]epub.Image, 0, len(references))

	for _, reference := range references {
		resolved, found := resolveImage(bookDir, reference)
		if !found {
			continue
		}

		data, err := os.ReadFile(resolved)
		if err != nil {
			continue
		}

		name := filepath.Base(resolved)
		mediaType := mime.TypeByExtension(filepath.Ext(name))
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}

		collected = append(collected, epub.Image{
			Source:    reference,
			Name:      name,
			MediaType: mediaType,
			Data:      data,
		})
	}

	return collected
}
