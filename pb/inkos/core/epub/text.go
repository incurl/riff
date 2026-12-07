package epub

import (
	"bytes"
	"strings"
)

// blockElements are the tags whose END of content is a paragraph break.
//
// # Why these and not every tag
//
// A paragraph break is where prose separates, and losing it runs two paragraphs
// into one — which for the reconstruction means a quotation that spans a seam the
// author never wrote. An inline tag (`<em>`, `<a>`) must NOT break the line, or
// every emphasised word becomes its own paragraph.
var blockElements = map[string]bool{
	"p": true, "div": true, "section": true, "article": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"li": true, "blockquote": true, "tr": true, "pre": true, "figcaption": true,
}

// voidBreakElements end a line without an end tag.
var voidBreakElements = map[string]bool{"br": true, "hr": true}

// skippedElements are dropped with their contents.
//
// They are not prose, and a `<style>` block read as text is a chapter of CSS.
var skippedElements = map[string]bool{"script": true, "style": true, "head": true}

// DocumentText extracts a document's prose as paragraphs.
//
// # It is a STRIPPER, not an XHTML parser
//
// An EPUB requires XHTML, and a real library is full of files that are not
// well-formed XML: an unclosed `<br>`, a bare `&`, a stray `<`. An XML parser would
// refuse the whole document, and refusing a chapter costs the author that chapter.
// So the text is walked rather than parsed, which tolerates broken markup by
// construction.
//
// The COST is that a `<` in prose (a mathematical comparison, say) is treated as
// the start of a tag. That is the trade this reader makes deliberately: a mangled
// comparison is local, while a refused chapter is a hole in the book.
func DocumentText(document []byte) string {
	var builder strings.Builder

	var pending strings.Builder

	// flush ends the current paragraph, if it holds anything.
	flush := func() {
		text := collapseSpace(decodeEntities(pending.String()))
		pending.Reset()

		if text == "" {
			return
		}

		if builder.Len() > 0 {
			builder.WriteString("\n\n")
		}

		builder.WriteString(text)
	}

	index := 0

	for index < len(document) {
		character := document[index]

		if character != '<' {
			pending.WriteByte(character)
			index++

			continue
		}

		// A tag. Find its end, tolerating a `<` that is not markup by looking for the
		// closing bracket on the same stretch of text.
		end := bytes.IndexByte(document[index:], '>')
		if end < 0 {
			// No closing bracket anywhere: the rest is not markup, so it is prose.
			pending.Write(document[index:])

			break
		}

		tag := string(document[index+1 : index+end])
		index += end + 1

		name, closing := tagName(tag)

		if skippedElements[name] {
			if !closing {
				// Skip to the matching close tag. A document whose script block is
				// never closed loses its tail, which is the price of tolerating it.
				if close := indexASCIIFold(document[index:], "</"+name); close >= 0 {
					index += close

					continue
				}

				break
			}

			continue
		}

		if blockElements[name] || voidBreakElements[name] {
			flush()
		}
	}

	flush()

	return builder.String()
}

// DocumentTitle reads a document's title from its first heading.
//
// # Why the first heading and not <title>
//
// In an EPUB the `<title>` is often the BOOK's title, repeated in every document by
// a converter. The first `<h1>` is what the reader sees at the top of the chapter.
// When there is no heading the fallback is the chapter's own opening line, which is
// what the book looks like it is called.
func DocumentTitle(document []byte, text string) string {
	for _, heading := range []string{"<h1", "<h2", "<h3"} {
		start := indexASCIIFold(document, heading)
		if start < 0 {
			continue
		}

		open := bytes.IndexByte(document[start:], '>')
		if open < 0 {
			continue
		}

		bodyStart := start + open + 1

		end := indexASCIIFold(document[bodyStart:], "</"+heading[1:])
		if end < 0 {
			continue
		}

		if title := collapseSpace(decodeEntities(string(document[bodyStart : bodyStart+end]))); title != "" {
			return title
		}
	}

	return firstLine(text)
}

// indexASCIIFold finds needle in haystack, comparing ASCII letters case-insensitively.
//
// # Why not strings.ToLower
//
// Case-folding the WHOLE document and then using the offsets on the ORIGINAL is a
// bug: `strings.ToLower` may change a rune's byte length (Turkish `İ` becomes two
// bytes), so every offset after it is wrong — and this module writes Chinese books,
// so the assumption that text is ASCII is not one it can make. Comparing byte by
// byte only folds ASCII, which never changes a length.
func indexASCIIFold(haystack []byte, needle string) int {
	if len(needle) == 0 || len(haystack) < len(needle) {
		return -1
	}

	first := lowerASCII(needle[0])

	for start := 0; start+len(needle) <= len(haystack); start++ {
		if lowerASCII(haystack[start]) != first {
			continue
		}

		matched := true

		for offset := 1; offset < len(needle); offset++ {
			if lowerASCII(haystack[start+offset]) != lowerASCII(needle[offset]) {
				matched = false

				break
			}
		}

		if matched {
			return start
		}
	}

	return -1
}

// lowerASCII folds one byte, if it is an ASCII upper-case letter.
func lowerASCII(value byte) byte {
	if value >= 'A' && value <= 'Z' {
		return value + ('a' - 'A')
	}

	return value
}

// decodeEntities replaces the XML entities prose actually contains.
//
// # Why this is not optional
//
// An XHTML document escapes `&` as `&amp;`, and a chapter kept as `fish &amp;
// chips` is prose the author did not write. It also breaks the evidence rule's
// promise: the stored text would not match what a reader sees.
func decodeEntities(value string) string {
	if !strings.Contains(value, "&") {
		return value
	}

	replacer := strings.NewReplacer(
		"&lt;", "<",
		"&gt;", ">",
		"&quot;", `"`,
		"&apos;", "'",
		"&#39;", "'",
		"&nbsp;", " ",
		// Ampersand LAST, so `&amp;lt;` becomes `&lt;` rather than `<`.
		"&amp;", "&",
	)

	return replacer.Replace(value)
}

// firstLine returns a text's opening line, trimmed.
func firstLine(text string) string {
	if line, _, found := strings.Cut(text, "\n"); found {
		return collapseSpace(line)
	}

	return collapseSpace(text)
}

// tagName returns a tag's lower-cased element name and whether it was a close tag.
func tagName(tag string) (string, bool) {
	trimmed := strings.TrimSpace(tag)

	closing := strings.HasPrefix(trimmed, "/")
	trimmed = strings.TrimPrefix(trimmed, "/")

	// Attributes, and a self-closing slash, are not part of the name.
	if space := strings.IndexAny(trimmed, " \t\r\n/>"); space >= 0 {
		trimmed = trimmed[:space]
	}

	return strings.ToLower(trimmed), closing
}

// collapseSpace trims and collapses a run of whitespace.
//
// A document's source indentation is not prose: `<p>\n    He left.\n  </p>` reads
// as "He left." and a quotation taken from it must match the collapsed form, which
// is the form every other part of the module normalises to.
func collapseSpace(value string) string {
	return strings.Join(strings.Fields(value), " ")
}
