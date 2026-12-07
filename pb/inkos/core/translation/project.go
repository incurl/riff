package translation

import (
	"context"
	"fmt"
	"strings"
	"time"

	pkgerrors "github.com/pkg/errors"
)

// CreateProjectInput is what a new translation project is built from.
type CreateProjectInput struct {
	// ID is the project's id. It names the project's directory.
	ID string
	// Title is the project's title.
	Title string
	// SourceLanguage and TargetLanguage are the pair.
	SourceLanguage string
	TargetLanguage string
	// SourceText is the source, when it is given as text.
	SourceText string
	// SourceKind is what the source is: text, markdown, pdf or epub.
	SourceKind string
	// SegmentMaxChars is how many characters one segment holds. Zero means the
	// default.
	SegmentMaxChars int
	// Glossary are the terms the project starts with.
	Glossary []GlossaryTerm
	// Now is the clock. Nil means the wall clock.
	Now func() time.Time
}

// CreateProject builds a project and writes its source files.
//
// # THE SOURCE IS NEVER OVERWRITTEN
//
// The source chapters are written under `source/` and the translations under
// `translated/`. A translation that overwrote its source would destroy the only
// copy of the text the translation is supposed to be checked against — and a
// re-run could not tell which was which.
func CreateProject(ctx context.Context, store Store, input CreateProjectInput) (Manifest, error) {
	if strings.TrimSpace(input.ID) == "" {
		return Manifest{}, ErrNoProjectID
	}
	if strings.TrimSpace(input.SourceLanguage) == "" || strings.TrimSpace(input.TargetLanguage) == "" {
		return Manifest{}, ErrNoLanguages
	}
	if strings.TrimSpace(input.SourceText) == "" {
		return Manifest{}, ErrNoSource
	}

	now := time.Now
	if input.Now != nil {
		now = input.Now
	}

	stamp := now().UTC().Format(time.RFC3339)

	kind := strings.TrimSpace(input.SourceKind)
	if kind == "" {
		kind = "text"
	}

	maxChars := input.SegmentMaxChars
	if maxChars <= 0 {
		maxChars = DefaultSegmentMaxChars
	}

	chapters := SplitChapters(input.SourceText)

	manifest := Manifest{
		ID:             input.ID,
		Title:          strings.TrimSpace(input.Title),
		SourceLanguage: input.SourceLanguage,
		TargetLanguage: input.TargetLanguage,
		CreatedAt:      stamp,
		UpdatedAt:      stamp,
		SourceKind:     kind,
		SourcePath:     fmt.Sprintf("%s/source.md", input.ID),
		Chapters:       make([]ChapterManifest, 0, len(chapters)),
	}

	if manifest.Title == "" {
		manifest.Title = input.ID
	}

	for index, chapter := range chapters {
		number := index + 1

		sourcePath := fmt.Sprintf("%s/source/%04d.json", input.ID, number)
		translatedPath := fmt.Sprintf("%s/translated/%04d.json", input.ID, number)

		segments := SegmentText(chapter.Content, maxChars)
		file := ChapterFile{
			Number:         number,
			Title:          chapter.Title,
			SourceLanguage: input.SourceLanguage,
			TargetLanguage: input.TargetLanguage,
			Segments:       make([]Segment, 0, len(segments)),
		}

		for segmentIndex, text := range segments {
			file.Segments = append(file.Segments, Segment{Index: segmentIndex, Source: text})
		}

		if err := store.SaveChapter(ctx, sourcePath, file); err != nil {
			return Manifest{}, pkgerrors.Wrapf(err, "inkos/translation: could not write the source of chapter %d", number)
		}

		manifest.Chapters = append(manifest.Chapters, ChapterManifest{
			Number:         number,
			Title:          chapter.Title,
			SourcePath:     sourcePath,
			TranslatedPath: translatedPath,
			SegmentCount:   len(segments),
			CharCount:      len(chapter.Content),
		})
	}

	if err := store.SaveManifest(ctx, manifest); err != nil {
		return Manifest{}, pkgerrors.Wrap(err, "inkos/translation: could not write the manifest")
	}

	if len(input.Glossary) > 0 {
		if err := store.SaveGlossary(ctx, input.ID, MergeGlossaryTerms(nil, input.Glossary)); err != nil {
			return Manifest{}, pkgerrors.Wrap(err, "inkos/translation: could not write the glossary")
		}
	}

	return manifest, nil
}

// The refusals of a project that cannot be built.
var (
	// ErrNoProjectID means the project has no id, and the id names its directory.
	ErrNoProjectID = &projectError{message: "inkos/translation: a project needs an id"}
	// ErrNoLanguages means the language pair is incomplete.
	ErrNoLanguages = &projectError{message: "inkos/translation: a project needs a source and a target language"}
	// ErrNoSource means the source is empty.
	ErrNoSource = &projectError{message: "inkos/translation: a project needs a source"}
)

type projectError struct {
	message string
}

func (e *projectError) Error() string { return e.message }
