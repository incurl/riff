package translation

import (
	"strings"
	"testing"
)

// TestSplitChapters_ByNumberedHeading pins the numbered-chapter strategy.
func TestSplitChapters_ByNumberedHeading(t *testing.T) {
	source := "Chapter 1\n\nThe first.\n\nChapter 2\n\nThe second.\n"

	chapters := SplitChapters(source)
	if len(chapters) != 2 {
		t.Fatalf("got %d chapters, want 2: %+v", len(chapters), chapters)
	}
	if chapters[0].Title != "Chapter 1" || chapters[0].Content != "The first." {
		t.Errorf("the first chapter is %+v", chapters[0])
	}
	if chapters[1].Content != "The second." {
		t.Errorf("the second chapter is %+v", chapters[1])
	}
}

// TestSplitChapters_ByChineseHeading pins the Chinese ordinal form, which the
// format itself uses.
func TestSplitChapters_ByChineseHeading(t *testing.T) {
	source := "第一章 起\n\n开头。\n\n第二章 承\n\n接下来。\n"

	chapters := SplitChapters(source)
	if len(chapters) != 2 {
		t.Fatalf("got %d chapters, want 2: %+v", len(chapters), chapters)
	}
	if chapters[0].Title != "起" || chapters[1].Title != "承" {
		t.Errorf("the titles are %q and %q", chapters[0].Title, chapters[1].Title)
	}
}

// TestSplitChapters_ByMarkdownHeading pins the Markdown strategy.
func TestSplitChapters_ByMarkdownHeading(t *testing.T) {
	source := "# The Opening\n\nFirst.\n\n## The Middle\n\nSecond.\n"

	chapters := SplitChapters(source)
	if len(chapters) != 2 {
		t.Fatalf("got %d chapters, want 2: %+v", len(chapters), chapters)
	}
	if chapters[0].Title != "The Opening" || chapters[1].Title != "The Middle" {
		t.Errorf("the titles are %q and %q", chapters[0].Title, chapters[1].Title)
	}
}

// TestSplitChapters_ASourceWithNoStructureIsOneChapter pins the third strategy.
//
// A source with no chapter structure is a DOCUMENT, and translating it as one
// document is the right answer — not a failure.
func TestSplitChapters_ASourceWithNoStructureIsOneChapter(t *testing.T) {
	chapters := SplitChapters("Just some prose.\n\nWith two paragraphs.\n")
	if len(chapters) != 1 {
		t.Fatalf("got %d chapters, want 1: %+v", len(chapters), chapters)
	}
	if chapters[0].Title != "Chapter 1" {
		t.Errorf("the title is %q", chapters[0].Title)
	}
}

// TestSplitChapters_AHeadingWithNoBodyIsSkipped pins the empty-chapter rule.
//
// A heading with nothing under it is not a chapter, and including it would give
// the model an empty segment to translate.
func TestSplitChapters_AHeadingWithNoBodyIsSkipped(t *testing.T) {
	source := "# Empty\n\n# Full\n\nProse.\n"

	chapters := SplitChapters(source)
	if len(chapters) != 1 {
		t.Fatalf("got %d chapters, want 1: %+v", len(chapters), chapters)
	}
	if chapters[0].Title != "Full" {
		t.Errorf("the title is %q", chapters[0].Title)
	}
}

// TestSegmentText_SplitsAtParagraphs pins the unit of segmentation.
func TestSegmentText_SplitsAtParagraphs(t *testing.T) {
	segments := SegmentText("First paragraph.\n\nSecond paragraph.\n\nThird.", 1200)
	if len(segments) != 3 {
		t.Fatalf("got %d segments, want 3: %+v", len(segments), segments)
	}
	if segments[0] != "First paragraph." {
		t.Errorf("the first segment is %q", segments[0])
	}
}

// TestSegmentText_ALongParagraphIsSplitAtSentences pins the over-long rule.
//
// A paragraph too long for one call is cut at a SENTENCE, because cutting it
// mid-sentence is what produces a translation of a fragment.
func TestSegmentText_ALongParagraphIsSplitAtSentences(t *testing.T) {
	paragraph := "One. Two. Three. Four. Five."

	segments := SegmentText(paragraph, 12)
	if len(segments) < 2 {
		t.Fatalf("got %d segments, want more than one: %+v", len(segments), segments)
	}

	for _, segment := range segments {
		if len(segment) > 12 {
			t.Errorf("a segment is %d characters, over the ceiling: %q", len(segment), segment)
		}
		if !strings.HasSuffix(segment, ".") {
			t.Errorf("a segment does not end at a sentence boundary: %q", segment)
		}
	}
}

// TestSegmentText_ADecimalPointIsNotASentenceBoundary pins the number rule.
//
// "3.14" cut into "3." and "14" is a translation of half a number.
func TestSegmentText_ADecimalPointIsNotASentenceBoundary(t *testing.T) {
	segments := SegmentText("The value is 3.14 exactly.", 1200)
	if len(segments) != 1 {
		t.Fatalf("got %d segments, want 1: %+v", len(segments), segments)
	}
	if !strings.Contains(segments[0], "3.14") {
		t.Errorf("the number was split: %q", segments[0])
	}
}

// TestSegmentText_EmptyTextIsNoSegments pins the empty case.
func TestSegmentText_EmptyTextIsNoSegments(t *testing.T) {
	if segments := SegmentText("   \n\n  ", 1200); len(segments) != 0 {
		t.Errorf("got %d segments, want none: %+v", len(segments), segments)
	}
}

// TestNormalizeText pins the normalisation rules.
func TestNormalizeText(t *testing.T) {
	got := NormalizeText("Line one.   \r\n\r\n\r\n\r\n\r\nLine two.")
	if strings.Contains(got, "\r") {
		t.Errorf("the carriage returns survived: %q", got)
	}
	if strings.Contains(got, "   \n") {
		t.Errorf("the trailing spaces survived: %q", got)
	}
	if strings.Contains(got, "\n\n\n\n") {
		t.Errorf("the blank-line run survived: %q", got)
	}
}

// TestStripHTML pins the HTML reduction.
func TestStripHTML(t *testing.T) {
	got := StripHTML(`<p>One</p><p>Two<br>Three</p><script>evil()</script>`)

	if strings.Contains(got, "evil") {
		t.Errorf("the script block survived: %q", got)
	}
	if strings.Contains(got, "<") {
		t.Errorf("the tags survived: %q", got)
	}
	if !strings.Contains(got, "One") || !strings.Contains(got, "Three") {
		t.Errorf("the text was lost: %q", got)
	}
}

// TestDecodeHTML pins the entity resolution.
func TestDecodeHTML(t *testing.T) {
	cases := map[string]string{
		"&amp;":  "&",
		"&lt;":   "<",
		"&gt;":   ">",
		"&quot;": "\"",
		"&#39;":  "'",
		"&#x41;": "A",
		"&#65;":  "A",
	}

	for input, want := range cases {
		if got := DecodeHTML(input); got != want {
			t.Errorf("DecodeHTML(%q) = %q, want %q", input, got, want)
		}
	}
}
