package epub

import (
	"path"
	"regexp"
	"strings"
)

// archivePath is where an image sits inside the archive.
//
// The images live beside the documents, so a document's relative reference
// ("fig.png") resolves to the copy without rewriting the reference into an
// absolute path.
func (i Image) archivePath() string {
	return contentDir + "/" + i.Name
}

// Images collects every chapter's images, deduplicated by their archive name.
//
// # The same picture can be in several chapters
//
// A cover or a figure the story keeps returning to is referenced from more than one
// chapter, and writing it twice under two names would make the archive carry the same
// bytes twice. The first occurrence wins, so the name is stable.
func (b Book) Images() []Image {
	seen := make(map[string]bool)
	collected := make([]Image, 0)

	for _, chapter := range b.Chapters {
		for _, image := range chapter.Images {
			if len(image.Data) == 0 {
				continue
			}

			prepared, usable := prepareImage(image)
			if !usable || seen[prepared.Name] {
				continue
			}

			seen[prepared.Name] = true

			collected = append(collected, prepared)
		}
	}

	return collected
}

// imageReferences matches an `src` attribute in an XHTML fragment.
//
// The pattern is deliberately narrow: an `img` tag's `src`, and nothing else. A
// general rewrite would touch every URL in the document, and the only URL that needs
// rewriting is the one pointing at a file the reader cannot reach.
var imageReferences = regexp.MustCompile(`(?i)(<img\b[^>]*?\ssrc=")([^"]*)(")`)

// rewriteImageReferences points a chapter's image references at the embedded copies.
//
// A reference that names no embedded image is LEFT ALONE: an image the caller could
// not read stays as it was, which shows a broken picture rather than a missing one.
// Both are wrong, and the broken one at least says what was meant.
func rewriteImageReferences(xhtml string, images []Image) string {
	if len(images) == 0 {
		return xhtml
	}

	bySource := make(map[string]string, len(images))
	for _, image := range images {
		bySource[image.Source] = image.Name
	}

	return imageReferences.ReplaceAllStringFunc(xhtml, func(match string) string {
		groups := imageReferences.FindStringSubmatch(match)
		if groups == nil {
			return match
		}

		name, known := bySource[groups[2]]
		if !known {
			return match
		}

		return groups[1] + name + groups[3]
	})
}

// safeArchiveName renders a file's name for the archive.
//
// The name must be safe on its own: a path with a separator in it would put the file
// outside the images directory, and a name with a traversal in it would put it
// anywhere at all. An empty result means the name is unusable.
func safeArchiveName(name string) string {
	cleaned := path.Base(strings.TrimSpace(name))
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}

	return cleaned
}

// prepareImage validates an image and gives it its archive name.
//
// The name is taken from the caller's Source when it is safe, and from the file's own
// name otherwise. A caller that offers a name with a separator in it gets a name
// without one, rather than a file outside the images directory.
func prepareImage(image Image) (Image, bool) {
	name := safeArchiveName(image.Name)
	if name == "" {
		name = safeArchiveName(image.Source)
	}
	if name == "" {
		return Image{}, false
	}

	image.Name = name

	return image, true
}
