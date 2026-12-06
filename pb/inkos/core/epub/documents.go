package epub

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
)

// containerXML points a reader at the OPF.
func containerXML() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="` + contentDir + `/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`
}

// contentOPF renders the package document: metadata, manifest and spine.
//
// The SPINE IS THE READING ORDER, and it is built from the same chapter list the
// manifest is, so the two cannot disagree. A book whose spine skips a chapter silently
// loses one.
func (b Book) contentOPF() string {
	var builder strings.Builder

	builder.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	builder.WriteString("<package xmlns=\"http://www.idpf.org/2007/opf\" version=\"3.0\" unique-identifier=\"bookid\">\n")
	builder.WriteString("  <metadata xmlns:dc=\"http://purl.org/dc/elements/1.1/\">\n")
	fmt.Fprintf(&builder, "    <dc:identifier id=\"bookid\">%s</dc:identifier>\n", escape(b.Identifier))
	fmt.Fprintf(&builder, "    <dc:title>%s</dc:title>\n", escape(b.Title))
	fmt.Fprintf(&builder, "    <dc:language>%s</dc:language>\n", escape(b.Language))
	if author := strings.TrimSpace(b.Author); author != "" {
		fmt.Fprintf(&builder, "    <dc:creator>%s</dc:creator>\n", escape(author))
	}
	builder.WriteString("  </metadata>\n")

	builder.WriteString("  <manifest>\n")
	builder.WriteString("    <item id=\"nav\" href=\"nav.xhtml\" media-type=\"application/xhtml+xml\" properties=\"nav\"/>\n")
	builder.WriteString("    <item id=\"style\" href=\"style.css\" media-type=\"text/css\"/>\n")
	for index, chapter := range b.Chapters {
		fmt.Fprintf(&builder, "    <item id=\"%s\" href=\"%s\" media-type=\"application/xhtml+xml\"/>\n",
			chapterID(index), chapterFileName(index, chapter.Number))
	}
	// Every embedded image is declared: a file in the archive that the manifest does
	// not name is a file the reader has no reason to look at.
	for index, image := range b.Images() {
		fmt.Fprintf(&builder, "    <item id=\"image-%d\" href=\"%s\" media-type=\"%s\"/>\n",
			index+1, image.Name, image.MediaType)
	}
	builder.WriteString("  </manifest>\n")

	builder.WriteString("  <spine>\n")
	for index := range b.Chapters {
		fmt.Fprintf(&builder, "    <itemref idref=\"%s\"/>\n", chapterID(index))
	}
	builder.WriteString("  </spine>\n")

	builder.WriteString("</package>\n")

	return builder.String()
}

// navXHTML renders the table of contents.
func (b Book) navXHTML() string {
	var builder strings.Builder

	builder.WriteString(xhtmlHeader(b.Title, b.Language))
	builder.WriteString("<body>\n  <nav epub:type=\"toc\" id=\"toc\">\n    <h1>" + escape(b.Title) + "</h1>\n    <ol>\n")

	for index, chapter := range b.Chapters {
		fmt.Fprintf(&builder, "      <li><a href=\"%s\">%s</a></li>\n",
			chapterFileName(index, chapter.Number), escape(chapterTitle(index, chapter)))
	}

	builder.WriteString("    </ol>\n  </nav>\n</body>\n</html>\n")

	return builder.String()
}

// chapterXHTML renders one chapter document.
func (b Book) chapterXHTML(index int, chapter Chapter) string {
	var builder strings.Builder

	title := chapterTitle(index, chapter)

	builder.WriteString(xhtmlHeader(title, b.Language))
	builder.WriteString("<body>\n  <section epub:type=\"chapter\">\n")
	fmt.Fprintf(&builder, "    <h1>%s</h1>\n", escape(title))

	// The fragment is inserted as XHTML and NOT re-escaped: it came from a renderer
	// that escaped its own text, and escaping it again would print the markup.
	//
	// The image references are rewritten FIRST, so the document points at the copy
	// inside the archive rather than at a path the reader cannot reach.
	builder.WriteString("    ")
	builder.WriteString(strings.TrimSpace(rewriteImageReferences(chapter.XHTML, chapter.Images)))
	builder.WriteString("\n")

	builder.WriteString("  </section>\n</body>\n</html>\n")

	return builder.String()
}

// xhtmlHeader renders the shared document prologue.
func xhtmlHeader(title, language string) string {
	return "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE html>\n" +
		"<html xmlns=\"http://www.w3.org/1999/xhtml\" xmlns:epub=\"http://www.idpf.org/2007/ops\" xml:lang=\"" +
		escape(language) + "\" lang=\"" + escape(language) + "\">\n" +
		"<head>\n" +
		"  <meta charset=\"utf-8\"/>\n" +
		"  <title>" + escape(title) + "</title>\n" +
		"  <link rel=\"stylesheet\" type=\"text/css\" href=\"style.css\"/>\n" +
		"</head>\n"
}

// chapterTitle falls back to the number when a chapter has no title.
func chapterTitle(index int, chapter Chapter) string {
	if trimmed := strings.TrimSpace(chapter.Title); trimmed != "" {
		return trimmed
	}

	number := chapter.Number
	if number < 1 {
		number = index + 1
	}

	return fmt.Sprintf("Chapter %d", number)
}

// bookStylesheet is deliberately plain: an export is for reading, not for typography,
// and a stylesheet is no place to hold an opinion about prose.
const bookStylesheet = "body { margin: 5%; line-height: 1.5; }\n" +
	"h1 { font-size: 1.4em; margin-bottom: 1em; }\n" +
	"p { margin: 0 0 0.85em 0; text-indent: 0; }\n" +
	"blockquote { margin: 1em 2em; font-style: italic; }\n" +
	"pre { white-space: pre-wrap; font-family: monospace; }\n"

// escape renders text for an XML text node.
func escape(value string) string {
	var buffer bytes.Buffer
	if err := xml.EscapeText(&buffer, []byte(value)); err != nil {
		// EscapeText cannot fail on a bytes.Buffer.
		return ""
	}

	return buffer.String()
}

// voidElement matches an HTML void element that is not already self-closed.
var voidElement = regexp.MustCompile(`(?i)<(br|hr|img|meta|link|input|source|wbr|col|area|embed|param|track)((?:[^>"']|"[^"]*"|'[^']*')*)>`)

// ToXHTML self-closes the HTML void elements in a fragment.
//
// # Why this exists
//
// The renderers in this codebase emit HTML5 (`<br>`, `<img src="...">`), and HTML5 is
// not XHTML: an EPUB content document is parsed as XML, where an unclosed void element
// is a fatal error. Readers differ in how loudly they complain, and a book that fails to
// open is not a book.
//
// The transform is narrow ON PURPOSE: only the void elements, and only when they are
// not already closed. A general HTML-to-XHTML conversion would be a parser, and a
// parser that is almost right mangles prose. Anything this misses makes a reader
// complain loudly rather than silently dropping text.
func ToXHTML(fragment string) string {
	return voidElement.ReplaceAllStringFunc(fragment, func(match string) string {
		trimmed := strings.TrimSpace(match)
		if strings.HasSuffix(trimmed, "/>") {
			return match
		}

		return strings.TrimSuffix(trimmed, ">") + "/>"
	})
}
