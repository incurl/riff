package inkos

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestChapterBodyOnlyLiftsTheOpeningHeading pins the edge cases of the heading lift.
//
// Only a heading that OPENS the prose is removed: a heading further down is structure
// and must survive, and a file with no heading at all is prose from its first line.
func TestChapterBodyOnlyLiftsTheOpeningHeading(t *testing.T) {
	cases := map[string]struct {
		content    string
		wantTitle  string
		wantBodySt string
	}{
		"opens with a heading": {
			content:    "# The Opening\n\nProse.\n",
			wantTitle:  "The Opening",
			wantBodySt: "Prose.",
		},
		"a heading later is structure": {
			content:    "Prose first.\n\n# A Later Heading\n\nMore.\n",
			wantTitle:  "A Later Heading",
			wantBodySt: "Prose first.",
		},
		"no heading at all": {
			content:    "Just prose.\n",
			wantTitle:  "",
			wantBodySt: "Just prose.",
		},
		"an empty heading is not a title": {
			content:    "# \n\nProse.\n",
			wantTitle:  "",
			wantBodySt: "",
		},
	}

	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, testCase.wantTitle, chapterHeading(testCase.content))

			body := strings.TrimSpace(chapterBody(testCase.content))
			assert.True(t, strings.HasPrefix(body, testCase.wantBodySt),
				"body %q should start %q", body, testCase.wantBodySt)

			// Whatever is left must NOT still carry the opening heading.
			if testCase.wantTitle != "" && strings.HasPrefix(strings.TrimSpace(testCase.content), "# ") {
				assert.NotContains(t, body, "# "+testCase.wantTitle)
			}
		})
	}
}

// TestChapterNumberFromFileFallsBackToPosition pins the file-name reader.
//
// A hand-made workspace may name its chapters anything; the fallback keeps the export
// in a stable order rather than collapsing every number to zero.
func TestChapterNumberFromFileFallsBackToPosition(t *testing.T) {
	assert.Equal(t, 7, chapterNumberFromFile("0007.md", 99))
	assert.Equal(t, 12, chapterNumberFromFile("12-the-crossing.md", 99))
	assert.Equal(t, 3, chapterNumberFromFile("prologue.md", 3))
	assert.Equal(t, 3, chapterNumberFromFile("0000.md", 3), "a zero is not a chapter number")
}
