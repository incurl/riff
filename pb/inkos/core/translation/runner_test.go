package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeModel is a ModelPort that answers from a script.
//
// It exists because the run is the part that must not be wrong, and the run can be
// driven without a model at all.
type fakeModel struct {
	// answers maps a batch size to the answer. A batch of N gets answers[N].
	answers map[int]TranslateResult
	// calls counts the translate calls.
	calls int
	// batches records the sizes of the batches asked for.
	batches []int
	// review is the reviewer's answer.
	review ReviewResult
	// hasReviewer says whether the port can review.
	hasReviewer bool
	// noTitle says the model returns no chapter title, whatever the batch size.
	noTitle bool
	// failWith is returned by the translate call, when set.
	failWith error
	// failFromCall is the call number the failure starts at. One means the FIRST
	// call fails; two means the first succeeds and the second fails.
	failFromCall int
}

func (f *fakeModel) HasReviewer() bool { return f.hasReviewer }

func (f *fakeModel) TranslateSegments(_ context.Context, request TranslateRequest) (TranslateResult, error) {
	f.calls++
	f.batches = append(f.batches, len(request.Segments))

	if f.failWith != nil && f.calls >= f.failFromCall {
		return TranslateResult{}, f.failWith
	}

	if answer, found := f.answers[len(request.Segments)]; found {
		return answer, nil
	}

	// The default: translate every segment into "T<index>".
	result := TranslateResult{}
	if !f.noTitle {
		result.ChapterTitle = "Translated " + request.ChapterTitle
	}
	for _, segment := range request.Segments {
		result.Segments = append(result.Segments, Segment{
			Index:  segment.Index,
			Target: fmt.Sprintf("T%d", segment.Index),
		})
	}

	return result, nil
}

func (f *fakeModel) ReviewChapter(_ context.Context, _ ReviewRequest) (ReviewResult, error) {
	return f.review, nil
}

// newTestStore returns a file store over a temporary directory.
func newTestStore(t *testing.T) *FileStore {
	t.Helper()

	return NewFileStore(t.TempDir())
}

// seedProject builds a project with two chapters of two segments each.
func seedProject(t *testing.T, store *FileStore) Manifest {
	t.Helper()

	manifest, err := CreateProject(context.Background(), store, CreateProjectInput{
		ID:             "book-1",
		Title:          "The Book",
		SourceLanguage: "en",
		TargetLanguage: "zh",
		SourceText:     "Chapter 1\n\nFirst para.\n\nSecond para.\n\nChapter 2\n\nThird para.\n\nFourth para.\n",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	return manifest
}

// TestRun_TranslatesEveryPendingSegment pins the basic run.
func TestRun_TranslatesEveryPendingSegment(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{}
	result, err := Run(context.Background(), store, "book-1", RunOptions{Model: model})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if result.TranslatedSegments != 4 {
		t.Errorf("translated %d segments, want 4", result.TranslatedSegments)
	}

	for _, chapter := range result.Manifest.Chapters {
		if !chapter.Translated() {
			t.Errorf("chapter %d is not translated: %+v", chapter.Number, chapter)
		}
	}
}

// TestRun_AResumedRunSkipsWhatIsAlreadyTranslated pins the resume.
//
// A segment with a target is left alone. A run that re-translated everything would
// spend the whole book's budget again on every retry — and would overwrite a
// translation an author had already reviewed.
func TestRun_AResumedRunSkipsWhatIsAlreadyTranslated(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	first := &fakeModel{}
	if _, err := Run(context.Background(), store, "book-1", RunOptions{Model: first}); err != nil {
		t.Fatalf("the first run: %v", err)
	}

	second := &fakeModel{}
	result, err := Run(context.Background(), store, "book-1", RunOptions{Model: second})
	if err != nil {
		t.Fatalf("the second run: %v", err)
	}

	if second.calls != 0 {
		t.Errorf("the second run made %d calls, want none", second.calls)
	}
	if result.TranslatedSegments != 0 {
		t.Errorf("the second run translated %d segments, want none", result.TranslatedSegments)
	}
}

// TestRun_TheProgressIsWrittenBeforeTheNextBatch pins the durability.
//
// A run that dies between batches must leave the work it finished on disk — that
// is what makes the run resumable at all.
func TestRun_TheProgressIsWrittenBeforeTheNextBatch(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	// A batch size of one, and a model whose SECOND call fails: the first segment
	// must already be on disk by then.
	model := &fakeModel{failWith: errors.New("the provider is down"), failFromCall: 2}

	if _, err := Run(context.Background(), store, "book-1", RunOptions{Model: model, BatchSize: 1}); err == nil {
		t.Fatal("the run should have failed")
	}

	// The first segment must be on disk.
	manifest, err := store.LoadManifest(context.Background(), "book-1")
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	chapter, err := store.LoadChapter(context.Background(), manifest.Chapters[0].TranslatedPath)
	if err != nil {
		t.Fatalf("the first chapter's translation is missing: %v", err)
	}

	if len(chapter.Segments) == 0 || chapter.Segments[0].Target == "" {
		t.Errorf("the first segment was not saved: %+v", chapter.Segments)
	}
}

// TestRun_AnAnswerWithAnUnknownSegmentIsRefused pins the validation.
//
// A segment the run did not ask for is an error. A run that folded it in would
// write a chapter whose segments are MISALIGNED — the target of segment three
// beside the source of segment four — and nothing would report it.
func TestRun_AnAnswerWithAnUnknownSegmentIsRefused(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	// The answer carries segment 99 INSTEAD of segment 1: every requested segment
	// is answered, and one that was never asked for comes back.
	//
	// The batch is one segment, so the missing-segment check cannot fire — the
	// refusal has to come from the unknown-segment rule alone.
	model := &fakeModel{answers: map[int]TranslateResult{
		1: {Segments: []Segment{{Index: 99, Target: "T99"}}},
	}}

	_, err := Run(context.Background(), store, "book-1", RunOptions{Model: model, BatchSize: 1})
	if !errors.Is(err, ErrSegmentMismatch) {
		t.Fatalf("the error is %v, want ErrSegmentMismatch", err)
	}

	// And the refusal names the unknown segment, so the operator can see WHICH
	// one the model invented.
	if !strings.Contains(err.Error(), "99") {
		t.Errorf("the error does not name the segment: %v", err)
	}
}

// TestRun_AnAnswerWithADuplicateSegmentIsRefused pins the duplicate rule.
func TestRun_AnAnswerWithADuplicateSegmentIsRefused(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{answers: map[int]TranslateResult{
		2: {Segments: []Segment{{Index: 0, Target: "T0"}, {Index: 0, Target: "again"}}},
	}}

	_, err := Run(context.Background(), store, "book-1", RunOptions{Model: model})
	if !errors.Is(err, ErrSegmentMismatch) {
		t.Fatalf("the error is %v, want ErrSegmentMismatch", err)
	}
}

// TestRun_AnAnswerMissingASegmentIsRefused pins the omission rule.
//
// A segment the run asked for and did not get back is an error: the chapter would
// otherwise be saved with a hole in it, and the manifest would report it as
// translated.
func TestRun_AnAnswerMissingASegmentIsRefused(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{answers: map[int]TranslateResult{
		2: {Segments: []Segment{{Index: 0, Target: "T0"}}},
	}}

	_, err := Run(context.Background(), store, "book-1", RunOptions{Model: model})
	if !errors.Is(err, ErrSegmentMismatch) {
		t.Fatalf("the error is %v, want ErrSegmentMismatch", err)
	}
}

// TestRun_AnEmptyTranslationIsRefused pins the empty rule.
func TestRun_AnEmptyTranslationIsRefused(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{answers: map[int]TranslateResult{
		2: {Segments: []Segment{{Index: 0, Target: "T0"}, {Index: 1, Target: "   "}}},
	}}

	_, err := Run(context.Background(), store, "book-1", RunOptions{Model: model})
	if !errors.Is(err, ErrTargetEmpty) {
		t.Fatalf("the error is %v, want ErrTargetEmpty", err)
	}
}

// TestRun_TheGlossaryTravelsForward pins the consistency mechanism.
//
// The glossary is what makes a translation CONSISTENT: the same word must be the
// same word in every chapter, and a model asked to translate chapter nine has no
// memory of chapter one.
func TestRun_TheGlossaryTravelsForward(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{answers: map[int]TranslateResult{
		2: {Segments: []Segment{{Index: 0, Target: "T0"}, {Index: 1, Target: "T1"}},
			Glossary: []GlossaryTerm{{Source: "dawn", Target: "黎明"}}},
	}}

	if _, err := Run(context.Background(), store, "book-1", RunOptions{Model: model}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	terms, err := store.LoadGlossary(context.Background(), "book-1")
	if err != nil {
		t.Fatalf("LoadGlossary: %v", err)
	}

	if len(terms) != 1 || terms[0].Source != "dawn" || terms[0].Target != "黎明" {
		t.Errorf("the glossary is %+v", terms)
	}
}

// TestRun_TheReviewIsRecorded pins the review.
func TestRun_TheReviewIsRecorded(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{
		hasReviewer: true,
		review: ReviewResult{
			Summary: "Two segments drift.",
			Observations: []Observation{
				{Code: "MEANING_DRIFT", Summary: "The first segment changes the subject.", Evidence: []string{"T0"}},
			},
		},
	}

	result, err := Run(context.Background(), store, "book-1", RunOptions{Model: model})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if result.ReviewedChapters != 2 {
		t.Errorf("reviewed %d chapters, want 2", result.ReviewedChapters)
	}

	if !strings.Contains(result.Report, "MEANING_DRIFT") {
		t.Errorf("the report does not carry the finding:\n%s", result.Report)
	}
	if !strings.Contains(result.Report, "T0") {
		t.Errorf("the report does not carry the evidence:\n%s", result.Report)
	}
}

// TestRun_WithoutAModelIsRefused pins the nil-model case.
func TestRun_WithoutAModelIsRefused(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	_, err := Run(context.Background(), store, "book-1", RunOptions{})
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("the error is %v, want ErrNoModel", err)
	}
}

// TestRun_TheTranslatedFileKeepsItsIdentity pins what the translated file carries.
//
// A translated file with only its segments is a file with no number and no
// languages — and a chapter file nobody can attribute to a chapter or to a
// language pair is a chapter file that cannot be checked.
func TestRun_TheTranslatedFileKeepsItsIdentity(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store)

	model := &fakeModel{}
	result, err := Run(context.Background(), store, "book-1", RunOptions{Model: model})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, chapter := range result.Manifest.Chapters {
		translated, loadErr := store.LoadChapter(context.Background(), chapter.TranslatedPath)
		if loadErr != nil {
			t.Fatalf("the translation of chapter %d is missing: %v", chapter.Number, loadErr)
		}

		if translated.Number != chapter.Number {
			t.Errorf("the translated file of chapter %d carries the number %d",
				chapter.Number, translated.Number)
		}
		if translated.SourceLanguage != "en" {
			t.Errorf("the translated file of chapter %d carries the source language %q",
				chapter.Number, translated.SourceLanguage)
		}
		if translated.TargetLanguage != "zh" {
			t.Errorf("the translated file of chapter %d carries the target language %q",
				chapter.Number, translated.TargetLanguage)
		}
	}
}

// TestRun_AResumedChapterKeepsItsTitle pins the title fallback.
//
// A translated file whose title was never translated — an empty title — falls
// back to the SOURCE's title. A chapter that loses its title on a resume is a
// chapter whose contents and heading no longer agree.
func TestRun_AResumedChapterKeepsItsTitle(t *testing.T) {
	store := newTestStore(t)
	manifest := seedProject(t, store)

	// A translated file with segments but no title: the shape a file written
	// before the title was ever set has.
	chapter := manifest.Chapters[0]
	titleless := ChapterFile{
		Number:   chapter.Number,
		Segments: []Segment{{Index: 0, Source: "First para.", Target: "T0"}},
	}
	if err := store.SaveChapter(context.Background(), chapter.TranslatedPath, titleless); err != nil {
		t.Fatalf("SaveChapter: %v", err)
	}

	// A model that returns NO chapter title: the case where the title was never
	// translated. The fake's default answer carries one, which would mask the
	// fallback.
	model := &fakeModel{noTitle: true}

	if _, err := Run(context.Background(), store, "book-1", RunOptions{Model: model}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	translated, err := store.LoadChapter(context.Background(), chapter.TranslatedPath)
	if err != nil {
		t.Fatalf("LoadChapter: %v", err)
	}

	if strings.TrimSpace(translated.Title) == "" {
		t.Errorf("the resumed chapter lost its title: %+v", translated)
	}
}

// TestMergeGlossaryTerms pins the merge.
//
// A term already present is UPDATED, not added twice: a glossary with two entries
// for the same word sends the model two answers to the same question.
func TestMergeGlossaryTerms(t *testing.T) {
	existing := []GlossaryTerm{{Source: "dawn", Target: "拂晓"}}
	incoming := []GlossaryTerm{{Source: "dawn", Target: "黎明"}, {Source: "dusk", Target: "黄昏"}}

	merged := MergeGlossaryTerms(existing, incoming)
	if len(merged) != 2 {
		t.Fatalf("got %d terms, want 2: %+v", len(merged), merged)
	}
	if merged[0].Target != "黎明" {
		t.Errorf("the existing term was not updated: %+v", merged[0])
	}
	if merged[1].Source != "dusk" {
		t.Errorf("the new term was not added: %+v", merged[1])
	}
}

// TestParseTranslateResponse pins the answer parsing.
func TestParseTranslateResponse(t *testing.T) {
	content := `{"chapter_title":"第一章","segments":[{"index":0,"target":"第一段"}],"glossary":[{"source":"dawn","target":"黎明"}]}`

	result, err := ParseTranslateResponse(content)
	if err != nil {
		t.Fatalf("ParseTranslateResponse: %v", err)
	}

	if result.ChapterTitle != "第一章" {
		t.Errorf("the title is %q", result.ChapterTitle)
	}
	if len(result.Segments) != 1 || result.Segments[0].Target != "第一段" {
		t.Errorf("the segments are %+v", result.Segments)
	}
	if len(result.Glossary) != 1 {
		t.Errorf("the glossary is %+v", result.Glossary)
	}
}

// TestParseTranslateResponse_ACodeFenceIsAccepted pins the fence tolerance.
//
// A model that wraps its JSON in a Markdown fence is a model that answered
// correctly, and refusing it would fail a good answer.
func TestParseTranslateResponse_ACodeFenceIsAccepted(t *testing.T) {
	content := "```json\n{\"segments\":[{\"index\":0,\"target\":\"x\"}]}\n```"

	result, err := ParseTranslateResponse(content)
	if err != nil {
		t.Fatalf("ParseTranslateResponse: %v", err)
	}
	if len(result.Segments) != 1 {
		t.Errorf("the segments are %+v", result.Segments)
	}
}

// TestParseTranslateResponse_AMalformedAnswerIsAnError pins the malformed case.
//
// A malformed answer is an ERROR, not an empty result: a run that treated it as
// "nothing translated" would advance the manifest and report the chapter as done.
func TestParseTranslateResponse_AMalformedAnswerIsAnError(t *testing.T) {
	for _, content := range []string{"", "not json at all", "{unclosed"} {
		if _, err := ParseTranslateResponse(content); err == nil {
			t.Errorf("ParseTranslateResponse(%q) accepted it", content)
		}
	}
}

// TestCreateProject_TheSourceIsSeparateFromTheTranslation pins the layout.
//
// The source is never overwritten by a translation: a translation that overwrote
// its source would destroy the only copy of the text the translation is checked
// against.
func TestCreateProject_TheSourceIsSeparateFromTheTranslation(t *testing.T) {
	store := newTestStore(t)
	manifest := seedProject(t, store)

	for _, chapter := range manifest.Chapters {
		if chapter.SourcePath == chapter.TranslatedPath {
			t.Fatalf("chapter %d shares one path for both", chapter.Number)
		}
		if !strings.HasPrefix(chapter.SourcePath, "book-1/source/") {
			t.Errorf("the source path is %q", chapter.SourcePath)
		}
		if !strings.HasPrefix(chapter.TranslatedPath, "book-1/translated/") {
			t.Errorf("the translated path is %q", chapter.TranslatedPath)
		}
	}
}

// TestFileStore_TheFilesAreOnDisk pins the store.
func TestFileStore_TheFilesAreOnDisk(t *testing.T) {
	root := t.TempDir()
	store := NewFileStore(root)
	seedProject(t, store)

	if _, err := os.Stat(filepath.Join(root, "book-1", "manifest.json")); err != nil {
		t.Errorf("the manifest is not on disk: %v", err)
	}

	manifest, err := store.LoadManifest(context.Background(), "book-1")
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	if len(manifest.Chapters) != 2 {
		t.Errorf("the manifest has %d chapters", len(manifest.Chapters))
	}

	// The manifest round-trips through JSON.
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if len(encoded) == 0 {
		t.Error("the manifest encoded to nothing")
	}
}
