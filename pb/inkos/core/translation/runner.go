package translation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	pkgerrors "github.com/pkg/errors"
)

// The runner's bounds.
//
// A batch is a handful of segments in one model call: enough to be worth the
// round trip, few enough that one bad segment does not cost the whole book.
const (
	// DefaultBatchSize is how many segments go in one call.
	DefaultBatchSize = 8
	// MaxBatchSize is the ceiling on a batch.
	MaxBatchSize = 32
)

// Store is where a project lives.
//
// It is an interface because the run is the part that must be testable without a
// disk, and because a project may live on disk, in memory, or somewhere else.
type Store interface {
	// LoadManifest reads the project's manifest. It returns an error when there is
	// none, which is how a caller tells a new project from an existing one.
	LoadManifest(ctx context.Context, projectID string) (Manifest, error)
	// SaveManifest writes the project's manifest.
	SaveManifest(ctx context.Context, manifest Manifest) error
	// LoadChapter reads one chapter's file.
	LoadChapter(ctx context.Context, path string) (ChapterFile, error)
	// SaveChapter writes one chapter's file.
	SaveChapter(ctx context.Context, path string, chapter ChapterFile) error
	// LoadGlossary reads the project's glossary.
	LoadGlossary(ctx context.Context, projectID string) ([]GlossaryTerm, error)
	// SaveGlossary writes the project's glossary.
	SaveGlossary(ctx context.Context, projectID string, terms []GlossaryTerm) error
}

// RunOptions are the knobs of one run.
type RunOptions struct {
	// Model is the port the run calls. It is required.
	Model ModelPort
	// BatchSize is how many segments go in one call. Zero means the default.
	BatchSize int
	// Now is the clock, for the manifest's stamps. Nil means the wall clock.
	Now func() time.Time
}

// RunResult is what a run did.
type RunResult struct {
	// Manifest is the project's state after the run.
	Manifest Manifest
	// TranslatedSegments is how many segments were translated in THIS run.
	TranslatedSegments int
	// ReviewedChapters is how many chapters were reviewed in this run.
	ReviewedChapters int
	// Report is the review report, when a reviewer ran.
	Report string
}

// Run translates every untranslated segment of a project.
//
// # IT RESUMES
//
// A segment with no target is pending, and a pending segment is translated. A
// segment with a target is left alone — so a run that dies half way through
// chapter nine resumes at chapter nine, and a chapter translated yesterday is not
// translated again today.
//
// That is what makes the run safe to interrupt, which matters because a book is
// minutes of model calls per chapter.
//
// # THE MODEL'S ANSWER IS VALIDATED, NOT TRUSTED
//
// The model is asked for JSON, and the answer is checked against the request: a
// segment the run did not ask for is an error, the same segment twice is an
// error, a segment with no translation is an error, and a segment the run asked
// for and did not get back is an error.
//
// A run that trusted the answer would write a chapter whose segments are
// MISALIGNED — the target of segment three beside the source of segment four —
// and the book would be wrong in a way nothing would report.
func Run(ctx context.Context, store Store, projectID string, options RunOptions) (RunResult, error) {
	if options.Model == nil {
		return RunResult{}, ErrNoModel
	}

	manifest, err := store.LoadManifest(ctx, projectID)
	if err != nil {
		return RunResult{}, pkgerrors.Wrap(err, "inkos/translation: could not load the manifest")
	}

	glossary, err := store.LoadGlossary(ctx, projectID)
	if err != nil {
		// A missing glossary is an empty one: it is an OPTIMISATION, not a
		// requirement, and refusing to translate without it would be absurd.
		glossary = nil
	}

	batchSize := options.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	if batchSize > MaxBatchSize {
		batchSize = MaxBatchSize
	}

	result := RunResult{Manifest: manifest}
	reportLines := []string{"# Translation Review", ""}

	for index := range manifest.Chapters {
		chapter := manifest.Chapters[index]

		source, loadErr := store.LoadChapter(ctx, chapter.SourcePath)
		if loadErr != nil {
			return result, pkgerrors.Wrapf(loadErr, "inkos/translation: could not load chapter %d", chapter.Number)
		}

		translated := source
		if existing, loadErr := store.LoadChapter(ctx, chapter.TranslatedPath); loadErr == nil {
			translated = existing

			// A translated file with no title is a file whose title was never
			// translated — the SOURCE's title is the fallback, not an empty
			// string. A chapter that loses its title on a resume is a chapter
			// whose contents and heading no longer agree.
			if strings.TrimSpace(translated.Title) == "" {
				translated.Title = source.Title
			}
		}

		// The pending segments: the ones with no translation yet.
		translatedByIndex := make(map[int]Segment, len(translated.Segments))
		for _, segment := range translated.Segments {
			translatedByIndex[segment.Index] = segment
		}

		pending := make([]Segment, 0)
		for _, segment := range source.Segments {
			if existing, found := translatedByIndex[segment.Index]; !found || strings.TrimSpace(existing.Target) == "" {
				pending = append(pending, segment)
			}
		}

		if len(pending) > 0 {
			for offset := 0; offset < len(pending); offset += batchSize {
				end := offset + batchSize
				if end > len(pending) {
					end = len(pending)
				}

				batch := pending[offset:end]

				translatedResult, translateErr := options.Model.TranslateSegments(ctx, TranslateRequest{
					SourceLanguage: manifest.SourceLanguage,
					TargetLanguage: manifest.TargetLanguage,
					ChapterTitle:   source.Title,
					Segments:       batch,
					Glossary:       glossary,
				})
				if translateErr != nil {
					return result, pkgerrors.Wrapf(translateErr, "inkos/translation: chapter %d", chapter.Number)
				}

				if err := applyTranslation(translatedByIndex, source.Segments, batch, translatedResult); err != nil {
					return result, pkgerrors.Wrapf(err, "inkos/translation: chapter %d", chapter.Number)
				}

				if translatedResult.ChapterTitle != "" {
					translated.Title = translatedResult.ChapterTitle
				}

				if len(translatedResult.Glossary) > 0 {
					glossary = MergeGlossaryTerms(glossary, translatedResult.Glossary)
					if err := store.SaveGlossary(ctx, projectID, glossary); err != nil {
						return result, pkgerrors.Wrap(err, "inkos/translation: could not save the glossary")
					}
				}

				// The progress is written BEFORE the next batch, so a run that dies
				// between batches leaves the work it finished on disk.
				merged := mergeSegments(source, translatedByIndex)
				merged.Title = translated.Title

				if err := store.SaveChapter(ctx, chapter.TranslatedPath, merged); err != nil {
					return result, pkgerrors.Wrapf(err, "inkos/translation: could not save chapter %d", chapter.Number)
				}

				result.TranslatedSegments += len(batch)
			}
		}

		// The chapter as it now stands.
		final := mergeSegments(source, translatedByIndex)
		final.Title = translated.Title

		// The review, when the port has one.
		if options.Model.HasReviewer() && countTranslated(final.Segments) > 0 {
			review, reviewErr := options.Model.ReviewChapter(ctx, ReviewRequest{
				SourceLanguage:     manifest.SourceLanguage,
				TargetLanguage:     manifest.TargetLanguage,
				ChapterTitle:       final.Title,
				SourceChapterTitle: source.Title,
				Segments:           final.Segments,
				Glossary:           glossary,
			})
			if reviewErr != nil {
				return result, pkgerrors.Wrapf(reviewErr, "inkos/translation: the review of chapter %d failed", chapter.Number)
			}

			result.ReviewedChapters++
			chapter.ReviewSummary = review.Summary

			reportLines = append(reportLines, "## "+final.Title, "", "- summary: "+review.Summary, "")
			for _, observation := range review.Observations {
				reportLines = append(reportLines, "- "+observation.Code+": "+observation.Summary)
				for _, evidence := range observation.Evidence {
					reportLines = append(reportLines, "  - evidence: "+evidence)
				}
			}
			reportLines = append(reportLines, "")
		}

		chapter.TranslatedSegments = countTranslated(final.Segments)
		if chapter.TranslatedSegments > 0 {
			chapter.Title = final.Title
		}
		manifest.Chapters[index] = chapter
	}

	result.Manifest = manifest
	result.Report = strings.TrimSpace(strings.Join(reportLines, "\n")) + "\n"

	return result, nil
}

// applyTranslation validates the model's answer and folds it into the translated set.
//
// The validation is the whole point of this function. The model is asked for JSON
// carrying each segment's index, and the index is what binds a translation to its
// source — so an answer with an unknown index, a duplicate index, an empty target
// or a MISSING segment is refused, rather than folded in.
func applyTranslation(translatedByIndex map[int]Segment, sourceSegments, batch []Segment, result TranslateResult) error {
	expected := make(map[int]bool, len(batch))
	for _, segment := range batch {
		expected[segment.Index] = true
	}

	returned := make(map[int]bool, len(result.Segments))

	for _, item := range result.Segments {
		if !expected[item.Index] {
			return pkgerrors.Wrapf(ErrSegmentMismatch, "segment %d was not requested", item.Index)
		}

		if returned[item.Index] {
			return pkgerrors.Wrapf(ErrSegmentMismatch, "segment %d was returned twice", item.Index)
		}

		if strings.TrimSpace(item.Target) == "" {
			return pkgerrors.Wrapf(ErrTargetEmpty, "segment %d", item.Index)
		}

		returned[item.Index] = true

		// The source of the segment, so the translated one carries it forward.
		original, found := findSegment(sourceSegments, item.Index)
		if !found {
			return pkgerrors.Wrapf(ErrSegmentMismatch, "source segment %d is missing", item.Index)
		}

		translatedByIndex[item.Index] = Segment{
			Index:  original.Index,
			Source: original.Source,
			Target: strings.TrimSpace(item.Target),
			Notes:  strings.TrimSpace(item.Notes),
		}
	}

	missing := make([]int, 0)
	for index := range expected {
		if !returned[index] {
			missing = append(missing, index)
		}
	}

	if len(missing) > 0 {
		slices.Sort(missing)

		return pkgerrors.Wrapf(ErrSegmentMismatch, "omitted segments: %v", missing)
	}

	return nil
}

// findSegment finds a segment by its index.
func findSegment(segments []Segment, index int) (Segment, bool) {
	for _, segment := range segments {
		if segment.Index == index {
			return segment, true
		}
	}

	return Segment{}, false
}

// mergeSegments returns the source's segments with their translations filled in.
//
// The SOURCE's order and count are authoritative: a translated segment for an index
// the source does not have is dropped, because a chapter with a segment the source
// never had is a chapter whose segments no longer line up.
//
// The chapter's IDENTITY comes from the source file too. A translated file that
// carried only its segments would be a file with no number and no languages — and
// a chapter file nobody can attribute to a chapter or to a language pair is a
// chapter file that cannot be checked.
func mergeSegments(source ChapterFile, translatedByIndex map[int]Segment) ChapterFile {
	merged := make([]Segment, 0, len(source.Segments))

	for _, original := range source.Segments {
		segment := original
		if translated, found := translatedByIndex[original.Index]; found {
			segment.Target = translated.Target
			segment.Notes = translated.Notes
		}
		merged = append(merged, segment)
	}

	return ChapterFile{
		Number:         source.Number,
		Title:          source.Title,
		SourceLanguage: source.SourceLanguage,
		TargetLanguage: source.TargetLanguage,
		Segments:       merged,
	}
}

// countTranslated counts the segments that have a translation.
func countTranslated(segments []Segment) int {
	count := 0
	for _, segment := range segments {
		if strings.TrimSpace(segment.Target) != "" {
			count++
		}
	}

	return count
}

// ErrNoModel means the run had no model to call.
var ErrNoModel = &noModelError{}

type noModelError struct{}

func (*noModelError) Error() string { return "inkos/translation: no model was configured" }

// FileStore is a Store that lives on disk.
//
// The layout is the project's own directory:
//
//	<root>/<projectID>/manifest.json
//	<root>/<projectID>/glossary.json
//	<root>/<projectID>/source/<chapter>.md
//	<root>/<projectID>/translated/<chapter>.md
//
// The source and the translation live in SEPARATE folders, so the source is never
// overwritten by a translation and a re-run can always tell which is which.
type FileStore struct {
	// Root is the directory the projects live under.
	Root string
}

// NewFileStore returns a store rooted at a directory.
func NewFileStore(root string) *FileStore { return &FileStore{Root: root} }

// projectDir is one project's directory.
func (s *FileStore) projectDir(projectID string) string {
	return filepath.Join(s.Root, projectID)
}

// LoadManifest reads a project's manifest.
func (s *FileStore) LoadManifest(_ context.Context, projectID string) (Manifest, error) {
	content, err := os.ReadFile(filepath.Join(s.projectDir(projectID), "manifest.json"))
	if err != nil {
		return Manifest{}, err
	}

	var manifest Manifest
	if err := json.Unmarshal(content, &manifest); err != nil {
		return Manifest{}, err
	}

	return manifest, nil
}

// SaveManifest writes a project's manifest.
func (s *FileStore) SaveManifest(_ context.Context, manifest Manifest) error {
	content, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}

	return writeFileAtomic(filepath.Join(s.projectDir(manifest.ID), "manifest.json"), content)
}

// LoadChapter reads one chapter's file.
func (s *FileStore) LoadChapter(_ context.Context, path string) (ChapterFile, error) {
	content, err := os.ReadFile(filepath.Join(s.Root, filepath.FromSlash(path)))
	if err != nil {
		return ChapterFile{}, err
	}

	var chapter ChapterFile
	if err := json.Unmarshal(content, &chapter); err != nil {
		return ChapterFile{}, err
	}

	return chapter, nil
}

// SaveChapter writes one chapter's file.
func (s *FileStore) SaveChapter(_ context.Context, path string, chapter ChapterFile) error {
	content, err := json.MarshalIndent(chapter, "", "  ")
	if err != nil {
		return err
	}

	return writeFileAtomic(filepath.Join(s.Root, filepath.FromSlash(path)), content)
}

// LoadGlossary reads a project's glossary.
func (s *FileStore) LoadGlossary(_ context.Context, projectID string) ([]GlossaryTerm, error) {
	content, err := os.ReadFile(filepath.Join(s.projectDir(projectID), "glossary.json"))
	if err != nil {
		return nil, err
	}

	var terms []GlossaryTerm
	if err := json.Unmarshal(content, &terms); err != nil {
		return nil, err
	}

	return terms, nil
}

// SaveGlossary writes a project's glossary.
func (s *FileStore) SaveGlossary(_ context.Context, projectID string, terms []GlossaryTerm) error {
	content, err := json.MarshalIndent(terms, "", "  ")
	if err != nil {
		return err
	}

	return writeFileAtomic(filepath.Join(s.projectDir(projectID), "glossary.json"), content)
}

// writeFileAtomic writes a file through a temporary one.
//
// A chapter file that is half-written is a chapter the run cannot resume from, so
// the write goes to a temporary file and is renamed into place: the rename is
// atomic, so the file is either the old one or the new one.
func writeFileAtomic(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	temporary, err := os.CreateTemp(filepath.Dir(path), ".inkos-translation-*")
	if err != nil {
		return err
	}
	name := temporary.Name()

	defer func() { _ = os.Remove(name) }()

	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}

	if err := temporary.Close(); err != nil {
		return err
	}

	return os.Rename(name, path)
}
