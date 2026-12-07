package translation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// The errors the model answer can produce.
var (
	// ErrEmptyResponse means the model answered with nothing.
	ErrEmptyResponse = errors.New("inkos/translation: the model returned an empty answer")
	// ErrMalformedResponse means the model's answer was not the JSON the run needs.
	ErrMalformedResponse = errors.New("inkos/translation: the model's answer was not valid JSON")
	// ErrSegmentMismatch means the model answered with segments the run did not ask
	// for, or with the same segment twice.
	ErrSegmentMismatch = errors.New("inkos/translation: the model returned segments that do not match the request")
	// ErrTargetEmpty means the model returned a segment with no translation.
	ErrTargetEmpty = errors.New("inkos/translation: the model returned an empty translation")
)

// GlossaryTerm is a word a translation pinned down.
//
// The glossary is what makes a translation CONSISTENT: the same word must be the
// same word in every chapter, and a model asked to translate chapter nine has no
// memory of chapter one. So the terms the model confirms travel forward.
type GlossaryTerm struct {
	// Source is the term in the source language.
	Source string `json:"source"`
	// Target is the term in the target language.
	Target string `json:"target"`
	// Note is an optional explanation.
	Note string `json:"note,omitempty"`
}

// Segment is one piece of a chapter.
type Segment struct {
	// Index is the segment's position in the chapter. It is the KEY: a model
	// returns the segments it translated, and the index is how a returned segment
	// is matched to its source.
	Index int `json:"index"`
	// Source is the segment's text.
	Source string `json:"source"`
	// Target is the translation, once there is one.
	Target string `json:"target,omitempty"`
	// Notes is what the model said about the translation.
	Notes string `json:"notes,omitempty"`
}

// ChapterFile is one chapter's source and its translation.
type ChapterFile struct {
	// Number is the chapter's number.
	Number int `json:"number"`
	// Title is the chapter's title.
	Title string `json:"title"`
	// SourceLanguage and TargetLanguage are the pair being translated between.
	SourceLanguage string `json:"source_language"`
	TargetLanguage string `json:"target_language"`
	// Segments are the chapter's pieces.
	Segments []Segment `json:"segments"`
}

// Manifest is the project's state.
//
// It is the answer to "where did this get to", and it is written after every
// chapter — so a run that dies half way leaves a manifest that says exactly
// which chapter failed and how far the last one got.
type Manifest struct {
	// ID is the project's id.
	ID string `json:"id"`
	// Title is the project's title.
	Title string `json:"title"`
	// SourceLanguage and TargetLanguage are the pair being translated between.
	SourceLanguage string `json:"source_language"`
	TargetLanguage string `json:"target_language"`
	// CreatedAt and UpdatedAt are the stamps.
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	// SourceKind is what the source was: text, markdown, pdf or epub.
	SourceKind string `json:"source_kind"`
	// SourcePath is the source file, relative to the project root.
	SourcePath string `json:"source_path"`
	// Chapters are the project's chapters, in order.
	Chapters []ChapterManifest `json:"chapters"`
}

// ChapterManifest is one chapter's progress.
type ChapterManifest struct {
	// Number is the chapter's number.
	Number int `json:"number"`
	// Title is the chapter's title.
	Title string `json:"title"`
	// SourcePath and TranslatedPath are the two files, relative to the project root.
	SourcePath     string `json:"source_path"`
	TranslatedPath string `json:"translated_path"`
	// SegmentCount is how many segments the chapter has.
	SegmentCount int `json:"segment_count"`
	// CharCount is how many characters the source holds.
	CharCount int `json:"char_count"`
	// TranslatedSegments is how many of them are translated.
	TranslatedSegments int `json:"translated_segments"`
	// ReviewSummary is what the reviewer said, once a chapter is reviewed.
	ReviewSummary string `json:"review_summary,omitempty"`
}

// Translated reports whether every segment of the chapter is translated.
func (c ChapterManifest) Translated() bool {
	return c.SegmentCount > 0 && c.TranslatedSegments >= c.SegmentCount
}

// TranslateRequest asks a model to translate a batch of segments.
type TranslateRequest struct {
	// SourceLanguage and TargetLanguage are the pair.
	SourceLanguage string
	TargetLanguage string
	// ChapterTitle is the chapter's title, which the model may translate too.
	ChapterTitle string
	// Segments are the segments to translate.
	Segments []Segment
	// Glossary are the terms pinned down so far.
	Glossary []GlossaryTerm
}

// TranslateResult is what a model returned.
type TranslateResult struct {
	// ChapterTitle is the translated title, when the model supplied one.
	ChapterTitle string
	// Segments are the translated segments, each carrying the index it answers.
	Segments []Segment
	// Glossary are the terms the model confirmed or added.
	Glossary []GlossaryTerm
}

// ReviewRequest asks a model to review a finished chapter.
type ReviewRequest struct {
	SourceLanguage string
	TargetLanguage string
	// ChapterTitle is the TRANSLATED title.
	ChapterTitle string
	// SourceChapterTitle is the original, so the reviewer can compare.
	SourceChapterTitle string
	Segments           []Segment
	Glossary           []GlossaryTerm
}

// ReviewResult is what a reviewer said.
type ReviewResult struct {
	// Summary is the reviewer's verdict in a sentence.
	Summary string
	// Observations are the specific problems, each with its evidence.
	Observations []Observation
}

// Observation is one finding of a review.
type Observation struct {
	// Code is the finding's kind.
	Code string `json:"code"`
	// Summary says what is wrong.
	Summary string `json:"summary"`
	// Evidence quotes the offending text.
	Evidence []string `json:"evidence,omitempty"`
}

// ModelPort is the seam between the run and the model.
//
// # WHY IT IS AN INTERFACE
//
// The run is the part that must not be wrong: which segments are pending, what
// happens when a batch fails, what is written to disk. None of that needs a
// model, and all of it can be tested against a fake one. The model is the part
// that costs money and returns prose.
//
// A seam that is an interface is also what makes the run testable at all: the
// upstream tests drive the whole runner against a stub, and so can these.
type ModelPort interface {
	// TranslateSegments translates a batch.
	TranslateSegments(ctx context.Context, request TranslateRequest) (TranslateResult, error)
	// ReviewChapter reviews a finished chapter.
	//
	// The review is OPTIONAL, and the port says so with a method rather than with
	// a nil check: comparing a METHOD VALUE to nil is always true, so a port whose
	// reviewer is absent would be called anyway — and the call would panic on a nil
	// receiver.
	ReviewChapter(ctx context.Context, request ReviewRequest) (ReviewResult, error)
	// HasReviewer reports whether the port can review a chapter.
	HasReviewer() bool
}

// MergeGlossaryTerms merges new terms into a glossary.
//
// A term already present is UPDATED rather than added twice: the newest
// translation of a word is the one the glossary keeps, and a glossary with two
// entries for the same word sends the model two answers to the same question.
//
// The order is stable — the glossary's order is the order the terms were
// confirmed in, which is the order a model reads them best in.
func MergeGlossaryTerms(existing []GlossaryTerm, incoming []GlossaryTerm) []GlossaryTerm {
	merged := make([]GlossaryTerm, 0, len(existing)+len(incoming))
	index := make(map[string]int, len(existing)+len(incoming))

	for _, term := range existing {
		if term.Source == "" {
			continue
		}

		if _, found := index[term.Source]; found {
			continue
		}

		index[term.Source] = len(merged)
		merged = append(merged, term)
	}

	for _, term := range incoming {
		if term.Source == "" || term.Target == "" {
			continue
		}

		if position, found := index[term.Source]; found {
			merged[position] = term
			continue
		}

		index[term.Source] = len(merged)
		merged = append(merged, term)
	}

	return merged
}

// translateResponse is the JSON shape the model is asked for.
//
// The model is asked for JSON rather than prose because the run has to MATCH a
// returned segment to its source, and a prose answer cannot be matched.
type translateResponse struct {
	ChapterTitle string `json:"chapter_title,omitempty"`
	Segments     []struct {
		Index  int    `json:"index"`
		Target string `json:"target"`
		Notes  string `json:"notes,omitempty"`
	} `json:"segments"`
	Glossary []struct {
		Source string `json:"source"`
		Target string `json:"target"`
		Note   string `json:"note,omitempty"`
	} `json:"glossary,omitempty"`
}

// ParseTranslateResponse decodes the model's answer.
//
// A malformed answer is an ERROR, not an empty result: a run that treated it as
// "nothing translated" would advance the manifest and report the chapter as done.
func ParseTranslateResponse(content string) (TranslateResult, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return TranslateResult{}, ErrEmptyResponse
	}

	// A model may wrap its JSON in a code fence.
	trimmed = stripCodeFence(trimmed)

	var parsed translateResponse
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return TranslateResult{}, ErrMalformedResponse
	}

	result := TranslateResult{ChapterTitle: strings.TrimSpace(parsed.ChapterTitle)}

	for _, segment := range parsed.Segments {
		result.Segments = append(result.Segments, Segment{
			Index:  segment.Index,
			Target: strings.TrimSpace(segment.Target),
			Notes:  strings.TrimSpace(segment.Notes),
		})
	}

	for _, term := range parsed.Glossary {
		result.Glossary = append(result.Glossary, GlossaryTerm{
			Source: strings.TrimSpace(term.Source),
			Target: strings.TrimSpace(term.Target),
			Note:   strings.TrimSpace(term.Note),
		})
	}

	return result, nil
}

// stripCodeFence removes a Markdown code fence around a JSON answer.
func stripCodeFence(content string) string {
	if !strings.HasPrefix(content, "```") {
		return content
	}

	content = strings.TrimPrefix(content, "```")

	// The opening fence may name a language.
	if index := strings.IndexByte(content, '\n'); index >= 0 {
		first := strings.TrimSpace(content[:index])
		if first == "" || !strings.ContainsAny(first, "{[") {
			content = content[index+1:]
		}
	}

	content = strings.TrimSuffix(strings.TrimSpace(content), "```")

	return strings.TrimSpace(content)
}
