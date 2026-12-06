package inkos

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/incurl/riff/pb/inkos/core/fsatomic"
)

// chaptersDir is where a book's prose lives, relative to the book's folder.
//
// It is upstream's layout (`chapters/0001.md` beside `story/state/`), so a workspace
// written by either implementation is readable by the other.
const chaptersDir = "chapters"

// chapterFileName renders a chapter's file name.
//
// Four digits, so the directory sorts in reading order. That is the whole reason the
// export can walk the folder without reading upstream's `chapters/index.json`: the
// names carry the order, and `os.ReadDir` returns them sorted.
func chapterFileName(number int) string {
	return fmt.Sprintf("%04d.md", number)
}

// storedChapter is one chapter read back from disk.
type storedChapter struct {
	// Number is the chapter's number, taken from the file name.
	Number int
	// Title is the heading the prose opens with, or empty when it has none.
	Title string
	// Content is the file's text, unchanged.
	Content string
	// Body is the prose without its opening heading.
	//
	// The heading becomes the chapter's <h1>, and a renderer turns `# Title` into an
	// <h1> of its own — so passing the whole file through prints the title twice, once
	// above the prose and once at the top of it. The title is lifted out, not repeated.
	Body string
}

// writeChapter persists a chapter's prose.
//
// # It goes through the journal
//
// fsatomic.Commit is the module's own writer. A chapter is minutes of model work, and
// a half-written file is a chapter lost; the commit journals the write, so a crash
// between the temp file and the rename is repaired on the next load.
func (m *Module) writeChapter(bookID string, number int, content string) error {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return err
	}

	path := filepath.Join(chaptersDir, chapterFileName(number))

	return fsatomic.Commit(directory, []fsatomic.Write{{Path: path, Data: []byte(content)}}, nil)
}

// readChapters reads a book's prose in reading order.
//
// An absent directory is NOT an error: a book whose first chapter has not been written
// yet is an empty book, and the caller decides whether that can be exported.
func (m *Module) readChapters(bookID string) ([]storedChapter, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(filepath.Join(directory, chaptersDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, err
	}

	chapters := make([]storedChapter, 0, len(entries))

	// ReadDir sorts by file name, so zero-padded names come back in reading order.
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".md") {
			continue
		}

		content, readErr := os.ReadFile(filepath.Join(directory, chaptersDir, name))
		if readErr != nil {
			return nil, readErr
		}

		chapters = append(chapters, storedChapter{
			Number:  chapterNumberFromFile(name, len(chapters)+1),
			Title:   chapterHeading(string(content)),
			Content: string(content),
			Body:    chapterBody(string(content)),
		})
	}

	return chapters, nil
}

// chapterNumberFromFile reads the leading digits of a chapter file's name.
//
// A name that carries none falls back to its position, which keeps an export of a
// hand-made workspace in a stable order rather than collapsing every number to zero.
func chapterNumberFromFile(name string, fallback int) int {
	digits := name
	if index := strings.IndexAny(name, "-."); index >= 0 {
		digits = name[:index]
	}

	number, err := strconv.Atoi(digits)
	if err != nil || number < 1 {
		return fallback
	}

	return number
}

// chapterHeading returns the prose's opening ATX heading, without its markers.
//
// The first `# ` line is the chapter's title by convention: it is what the pipeline
// writes and what a reader would call the chapter. A heading that is present but empty
// is treated as absent, so an empty title cannot reach the export's `<h1>`.
func chapterHeading(content string) string {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "# ") {
			continue
		}

		if title := strings.TrimSpace(strings.TrimPrefix(trimmed, "# ")); title != "" {
			return title
		}
	}

	return ""
}

// chapterBody returns the prose with its opening `# ` heading removed.
//
// Only the FIRST heading is removed, and only when it opens the prose: a heading
// further down is structure and must survive into the chapter.
func chapterBody(content string) string {
	lines := strings.Split(content, "\n")

	for index, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}

		if !strings.HasPrefix(strings.TrimSpace(line), "# ") {
			break
		}

		rest := lines[index+1:]
		if len(rest) > 0 && strings.TrimSpace(rest[0]) == "" {
			rest = rest[1:]
		}

		return strings.Join(rest, "\n")
	}

	return content
}
