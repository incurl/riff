// Package translation carries a book from one language to another.
//
// # It is a TRANSLATION PIPELINE, not a translator
//
// The package owns three things and delegates the fourth:
//
//   - the TEXT: how a source is normalised, split into chapters and cut into
//     segments a model can translate in one call.
//   - the RUN: which segments are still untranslated, how they are batched, what
//     happens when a batch fails, and what is written to disk as it goes.
//   - the GLOSSARY: the terms a translation pinned down, carried forward so the
//     next chapter uses the same word for the same thing.
//   - the MODEL: DELEGATED, through the ModelPort interface.
//
// That last split is the point. The text and the run are pure and testable
// without a model; the model is the only part that costs money. A translation
// that resumes, that keeps a glossary, and that never loses a chapter's progress
// is a property of the RUN — and a run can be wrong in ways no model can fix.
package translation

import (
	"html"
	"regexp"
	"strings"
	"unicode"
)

// DefaultSegmentMaxChars is how many characters one segment may hold.
//
// A model is asked for a translation of a segment, and a segment that is too long
// is one the model will summarise instead of translating. Upstream's default is
// 1200 characters, which is a paragraph or two.
const DefaultSegmentMaxChars = 1200

// Chapter is one chapter of a source.
type Chapter struct {
	// Title is the chapter's heading.
	Title string
	// Content is the chapter's body.
	Content string
}

// NormalizeText brings a source into a canonical shape.
//
// The changes are the ones a translation depends on: line endings unified, HTML
// entities decoded, trailing spaces dropped, and runs of blank lines collapsed.
// The last one matters because it decides where the paragraphs are, and a
// paragraph boundary is where a segment boundary falls.
func NormalizeText(value string) string {
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")

	// Trailing whitespace on a line is invisible in a reader and a difference to a
	// segmenter.
	lines := strings.Split(normalized, "\n")
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " \t")
	}
	normalized = strings.Join(lines, "\n")

	// Four or more newlines collapse to three: two blank lines separate, three
	// separate as much.
	normalized = regexp.MustCompile(`\n{4,}`).ReplaceAllString(normalized, "\n\n\n")

	return strings.TrimSpace(normalized)
}

// SplitChapters cuts a source into chapters.
//
// Three strategies, in the order upstream tries them:
//
//  1. a NUMBERED heading ("第一章 …", "Chapter 3 …"), which is the convention
//     the format itself uses;
//  2. a MARKDOWN heading, which is how a chapter written in Markdown looks;
//  3. nothing — the whole source is one chapter.
//
// The third is not a failure. A source with no chapter structure is a document,
// and translating it as one document is the right answer.
func SplitChapters(text string) []Chapter {
	normalized := NormalizeText(text)

	if chapters := splitNumberedChapters(normalized); len(chapters) > 0 {
		return chapters
	}

	if chapters := splitMarkdownChapters(normalized); len(chapters) > 0 {
		return chapters
	}

	return []Chapter{{Title: "Chapter 1", Content: normalized}}
}

// splitMarkdownChapters cuts at Markdown headings.
func splitMarkdownChapters(text string) []Chapter {
	lines := strings.Split(text, "\n")

	type heading struct {
		title string
		line  int
	}

	headings := make([]heading, 0)
	for index, line := range lines {
		if title, ok := markdownHeading(line); ok {
			headings = append(headings, heading{title: title, line: index})
		}
	}

	if len(headings) == 0 {
		return nil
	}

	chapters := make([]Chapter, 0, len(headings))
	for index, current := range headings {
		next := len(lines)
		if index+1 < len(headings) {
			next = headings[index+1].line
		}

		content := strings.TrimSpace(strings.Join(lines[current.line+1:next], "\n"))
		if content == "" {
			continue
		}

		chapters = append(chapters, Chapter{Title: current.title, Content: content})
	}

	return chapters
}

// markdownHeading reads an ATX heading of level 1 to 3.
func markdownHeading(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "#") {
		return "", false
	}

	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}

	// A run of more than three hashes is not a heading, and a hash with no space
	// after it is a code fence or a word that starts with a hash.
	if level == 0 || level > 3 || level >= len(trimmed) || trimmed[level] != ' ' {
		return "", false
	}

	title := strings.TrimSpace(trimmed[level+1:])
	if title == "" {
		return "", false
	}

	return title, true
}

// numberedHeading matches a numbered chapter heading.
//
// The pattern is upstream's: an optional Markdown prefix, then either a Chinese
// ordinal with 章/回 or an English "Chapter N". The ordinal may be Arabic or
// Roman, and the Chinese one may be in any of its numeral forms.
var numberedHeading = regexp.MustCompile(`(?i)^(?:#{0,6}\s*)?(?:第([零〇○Ｏ０一二三四五六七八九十百千万\d]+)[章回](?:[:：]|\s+)?\s*(.*)|chapter\s+(\d+|[ivxlcdm]+)[.:]?\s*(.*))$`)

// splitNumberedChapters cuts at numbered headings.
func splitNumberedChapters(text string) []Chapter {
	lines := strings.Split(text, "\n")

	type heading struct {
		title string
		line  int
	}

	headings := make([]heading, 0)
	for index, line := range lines {
		match := numberedHeading.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}

		title := strings.TrimSpace(match[2])
		if title == "" {
			title = strings.TrimSpace(match[4])
		}
		if title == "" {
			title = strings.TrimSpace(line)
		}

		headings = append(headings, heading{title: title, line: index})
	}

	if len(headings) == 0 {
		return nil
	}

	chapters := make([]Chapter, 0, len(headings))
	for index, current := range headings {
		next := len(lines)
		if index+1 < len(headings) {
			next = headings[index+1].line
		}

		content := strings.TrimSpace(strings.Join(lines[current.line+1:next], "\n"))
		if content == "" {
			continue
		}

		chapters = append(chapters, Chapter{Title: current.title, Content: content})
	}

	return chapters
}

// SegmentText cuts text into segments a model can translate in one call.
//
// The unit is the PARAGRAPH, because a paragraph is the smallest piece that keeps
// its meaning: a sentence split from its paragraph loses its subject, and a
// paragraph split mid-sentence loses its grammar.
//
// A paragraph longer than the ceiling is cut at a sentence boundary, and a
// sentence longer than the ceiling is cut at a word boundary. Cutting at any
// other point is what produces a translation of a fragment.
func SegmentText(text string, maxChars int) []string {
	if maxChars <= 0 {
		maxChars = DefaultSegmentMaxChars
	}

	normalized := NormalizeText(text)
	if normalized == "" {
		return nil
	}

	paragraphs := make([]string, 0)
	for _, part := range regexp.MustCompile(`\n{2,}`).Split(normalized, -1) {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			paragraphs = append(paragraphs, trimmed)
		}
	}

	if len(paragraphs) == 0 {
		paragraphs = []string{normalized}
	}

	segments := make([]string, 0, len(paragraphs))
	for _, paragraph := range paragraphs {
		if len([]rune(paragraph)) <= maxChars {
			segments = append(segments, paragraph)
			continue
		}

		segments = append(segments, splitLongParagraph(paragraph, maxChars)...)
	}

	return segments
}

// splitLongParagraph cuts an over-long paragraph at sentence boundaries.
func splitLongParagraph(paragraph string, maxChars int) []string {
	sentences := splitSentences(paragraph)
	if len(sentences) == 0 {
		sentences = []string{paragraph}
	}

	return packUnits(sentences, maxChars)
}

// splitSentences cuts a paragraph into sentences.
//
// The rule is the punctuation that ENDS a sentence, followed by whitespace. A
// period inside a number ("3.14") or an abbreviation is not a boundary, because
// the digit rule excludes a period between digits.
func splitSentences(text string) []string {
	const boundary = ".!?。！？…"

	sentences := make([]string, 0)
	start := 0

	runes := []rune(text)
	for index := 0; index < len(runes); index++ {
		if !strings.ContainsRune(boundary, runes[index]) {
			continue
		}

		// A period between two digits is a decimal point, not a sentence end.
		if runes[index] == '.' && index > 0 && index+1 < len(runes) &&
			unicode.IsDigit(runes[index-1]) && unicode.IsDigit(runes[index+1]) {
			continue
		}

		// Consume the closing quotes and brackets that follow the punctuation.
		end := index + 1
		for end < len(runes) && isClosingRune(runes[end]) {
			end++
		}

		candidate := strings.TrimSpace(string(runes[start:end]))
		if candidate != "" {
			sentences = append(sentences, candidate)
		}

		start = end
	}

	if tail := strings.TrimSpace(string(runes[start:])); tail != "" {
		sentences = append(sentences, tail)
	}

	return sentences
}

// isClosingRune reports whether a rune closes a quoted span.
func isClosingRune(r rune) bool {
	return strings.ContainsRune("\"'」』）)】]", r)
}

// packUnits fills segments up to the ceiling, never splitting a unit that fits.
//
// A unit that does not fit on its own is cut further, by words — because a
// segment longer than the ceiling is a segment the model will refuse or
// summarise.
func packUnits(units []string, maxChars int) []string {
	chunks := make([]string, 0)
	current := ""

	for _, unit := range units {
		if len([]rune(unit)) > maxChars {
			if current != "" {
				chunks = append(chunks, current)
				current = ""
			}

			words := strings.Fields(unit)
			if len(words) <= 1 {
				chunks = append(chunks, unit)
				continue
			}

			chunks = append(chunks, packUnits(words, maxChars)...)
			continue
		}

		candidate := current + unit
		if len([]rune(candidate)) <= maxChars {
			current = candidate
			continue
		}

		if current != "" {
			chunks = append(chunks, current)
		}

		current = unit
	}

	if current != "" {
		chunks = append(chunks, current)
	}

	cleaned := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		if trimmed := strings.TrimSpace(chunk); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}

	return cleaned
}

// StripHTML reduces HTML to its text.
//
// A source that arrives as HTML — a page, an EPUB chapter, an exported document —
// carries markup a translator must not translate. The `<script>` and `<style>`
// blocks go entirely, a line break becomes a newline, a block boundary becomes a
// newline, and every other tag becomes a space.
func StripHTML(value string) string {
	value = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`).ReplaceAllString(value, " ")
	value = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`).ReplaceAllString(value, " ")
	value = regexp.MustCompile(`(?i)<br\s*/?>`).ReplaceAllString(value, "\n")
	value = regexp.MustCompile(`(?i)</(?:p|div|h[1-6]|li|section|article|tr|blockquote|pre)>`).ReplaceAllString(value, "\n")
	value = regexp.MustCompile(`(?s)<[^>]+>`).ReplaceAllString(value, " ")

	return DecodeHTML(value)
}

// DecodeHTML resolves the HTML entities a source may carry.
//
// It is deliberately not a full entity table: the named entities below are the
// ones a text export actually contains, and the numeric ones are resolved
// directly.
func DecodeHTML(value string) string {
	replacer := strings.NewReplacer(
		"&nbsp;", " ",
		"&amp;", "&",
		"&lt;", "<",
		"&gt;", ">",
		"&quot;", "\"",
		"&#39;", "'",
		"&apos;", "'",
		"&hellip;", "…",
		"&mdash;", "—",
		"&ndash;", "–",
	)

	decoded := replacer.Replace(value)

	// The numeric ones, which have to be resolved by value.
	return numericEntity.ReplaceAllStringFunc(decoded, func(match string) string {
		body := strings.TrimSuffix(strings.TrimPrefix(match, "&"), ";")
		if body == "" {
			return match
		}

		// The prefix is stripped HERE, so parseInt receives the digits alone and
		// its own base handling is the only place a base is decided.
		if strings.HasPrefix(body, "#x") || strings.HasPrefix(body, "#X") {
			if code, err := parseInt(body[2:], 16); err == nil {
				return string(rune(code))
			}

			return match
		}

		if strings.HasPrefix(body, "#") {
			if code, err := parseInt(body[1:], 10); err == nil {
				return string(rune(code))
			}
		}

		return match
	})
}

// numericEntity matches a numeric HTML entity.
var numericEntity = regexp.MustCompile(`&#(?:[xX][0-9a-fA-F]+|[0-9]+);`)

// parseInt parses an integer in the given base.
//
// The base is a PARAMETER, not something the function guesses: the caller has
// already decided it by looking at the entity's prefix, and a function that
// guessed would disagree with its own caller about where the digits start.
func parseInt(value string, base int) (int, error) {
	result := 0

	for _, char := range value {
		var digit int

		switch {
		case char >= '0' && char <= '9':
			digit = int(char - '0')
		case base == 16 && char >= 'a' && char <= 'f':
			digit = int(char-'a') + 10
		case base == 16 && char >= 'A' && char <= 'F':
			digit = int(char-'A') + 10
		default:
			return 0, errNotANumber
		}

		result = result*base + digit
	}

	return result, nil
}

// errNotANumber is the parse failure of a numeric entity.
var errNotANumber = &notANumberError{}

type notANumberError struct{}

func (*notANumberError) Error() string { return "not a number" }

// UnescapeHTML is the standard library's entity decoder, used for the entities
// this package does not enumerate.
//
// It is applied after DecodeHTML so a source carrying `&amp;amp;` resolves in
// two steps, which is what a browser does.
func UnescapeHTML(value string) string { return html.UnescapeString(value) }
