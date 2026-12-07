package epub

import (
	"archive/zip"
	"encoding/xml"
	"io"
	"path"
	"strings"

	pkgerrors "github.com/pkg/errors"
)

// containerPath reads META-INF/container.xml for the package document's location.
//
// # Why the path is discovered rather than assumed
//
// `OEBPS/content.opf` is the common layout and it is not the required one: the
// container file is what says where the package document is, and an archive that
// puts it elsewhere is a valid EPUB.
func readContainerPath(reader *zip.Reader) (string, error) {
	content, err := readMember(reader, "META-INF/container.xml")
	if err != nil {
		return "", pkgerrors.New("inkos/epub: META-INF/container.xml is missing, so the archive is not an EPUB")
	}

	var container struct {
		Rootfiles []struct {
			FullPath string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}

	if err := xml.Unmarshal(content, &container); err != nil {
		return "", pkgerrors.Wrap(err, "inkos/epub: META-INF/container.xml is not readable")
	}

	for _, rootfile := range container.Rootfiles {
		if strings.TrimSpace(rootfile.FullPath) != "" {
			return rootfile.FullPath, nil
		}
	}

	return "", pkgerrors.New("inkos/epub: the container names no package document")
}

// spineDocuments returns the package document's content documents, in order.
func spineDocuments(opf []byte) ([]string, error) {
	var pkg struct {
		Manifest []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"manifest>item"`
		Spine []struct {
			IDRef string `xml:"idref,attr"`
		} `xml:"spine>itemref"`
	}

	if err := xml.Unmarshal(opf, &pkg); err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/epub: the package document is not readable")
	}

	hrefs := make(map[string]string, len(pkg.Manifest))
	propertiesByID := make(map[string]string, len(pkg.Manifest))

	for _, entry := range pkg.Manifest {
		hrefs[entry.ID] = entry.Href
		propertiesByID[entry.ID] = entry.Properties
	}

	documents := make([]string, 0, len(pkg.Spine))

	for _, reference := range pkg.Spine {
		href, found := hrefs[reference.IDRef]
		if !found || strings.TrimSpace(href) == "" {
			// A spine entry with no manifest item is a broken package: skip it rather
			// than refusing a book whose other chapters are fine.
			continue
		}

		if hasProperty(propertiesByID[reference.IDRef], "nav") {
			// The nav document is the table of contents. It reads as a list of
			// chapter titles, which would import as a chapter of its own.
			continue
		}

		documents = append(documents, href)
	}

	if len(documents) == 0 {
		return nil, pkgerrors.New("inkos/epub: the package document declares no chapters")
	}

	return documents, nil
}

// hasProperty reports whether a manifest item's properties list names one.
func hasProperty(properties, wanted string) bool {
	for _, property := range strings.Fields(properties) {
		if property == wanted {
			return true
		}
	}

	return false
}

// readMember decompresses one archive member, bounded.
func readMember(reader *zip.Reader, name string) ([]byte, error) {
	// A reader may strip a leading "./" or write the path with a different
	// separator; the archive's own names are the authority, so a miss is a miss.
	cleaned := strings.TrimPrefix(path.Clean("/"+name), "/")

	for _, entry := range reader.File {
		if strings.TrimPrefix(path.Clean("/"+entry.Name), "/") != cleaned {
			continue
		}

		file, err := entry.Open()
		if err != nil {
			return nil, err
		}

		// The ceiling is applied to what is READ, not to the header's claim: a
		// declared size is the attacker's to choose.
		content, readErr := io.ReadAll(io.LimitReader(file, maxDocumentBytes+1))
		_ = file.Close()

		if readErr != nil {
			return nil, readErr
		}

		if len(content) > maxDocumentBytes {
			return nil, pkgerrors.New("inkos/epub: the member exceeds the document ceiling")
		}

		return content, nil
	}

	return nil, pkgerrors.Errorf("inkos/epub: the archive has no %q", name)
}
