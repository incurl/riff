package translation

import (
	"context"
	"encoding/json"
	"strings"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/llm"
)

// LLMModel is a ModelPort backed by a model client.
//
// # IT ASKS FOR JSON, NOT PROSE
//
// The run has to bind a returned translation to its source segment, and the only
// way to do that is for the answer to carry each segment's index. A prose answer
// cannot be matched, so a model that answers in prose has translated a book into
// something nobody can line up with its source.
//
// The prompt asks for JSON and the answer is parsed; an answer that is not JSON
// is an error, not an empty translation.
type LLMModel struct {
	// Client is the model to call.
	Client llm.Client
	// MaxTokens bounds one answer. Zero means the default.
	MaxTokens int
}

// translatePrompt is the system prompt for a batch.
//
// It states the job and the answer contract, and the contract is the part that
// matters: the model is told to preserve facts and to return the segments by
// index, because a model that invents a segment is a book with a hole in it.
const translatePrompt = `You are a literary translator.

Translate each supplied segment from the source language into the target language.

Rules:
- Preserve every fact, name, term and point of view from the source. Do not add,
  drop or summarise.
- Use the supplied glossary for any term it covers, and add a term to the
  glossary when the source fixes a translation of a recurring word.
- Return ONLY the segments you were given, each with its own index.
- The title may be translated when a translated title is supplied.

Answer with JSON of this shape and nothing else:
{"chapter_title":"...","segments":[{"index":0,"target":"..."}],"glossary":[{"source":"...","target":"..."}]}`

// reviewPrompt is the system prompt for a chapter review.
//
// A reviewer does not translate; it reports what is wrong, with the evidence.
const reviewPrompt = `You are reviewing a literary translation.

Compare each translated segment with its source and report what is wrong.

Look for: meaning that changed, facts that were dropped or invented, terms that
contradict the glossary, and passages that are untranslated.

Answer with JSON of this shape and nothing else:
{"summary":"...","observations":[{"code":"...","summary":"...","evidence":["..."]}]}`

// NewLLMModel returns a model port backed by a client.
func NewLLMModel(client llm.Client, maxTokens int) *LLMModel {
	return &LLMModel{Client: client, MaxTokens: maxTokens}
}

// TranslateSegments translates a batch of segments.
func (m *LLMModel) TranslateSegments(ctx context.Context, request TranslateRequest) (TranslateResult, error) {
	if m.Client == nil {
		return TranslateResult{}, ErrNoModel
	}

	payload, err := json.MarshalIndent(struct {
		SourceLanguage string         `json:"source_language"`
		TargetLanguage string         `json:"target_language"`
		ChapterTitle   string         `json:"chapter_title"`
		Glossary       []GlossaryTerm `json:"glossary,omitempty"`
		Segments       []struct {
			Index  int    `json:"index"`
			Source string `json:"source"`
		} `json:"segments"`
	}{
		SourceLanguage: request.SourceLanguage,
		TargetLanguage: request.TargetLanguage,
		ChapterTitle:   request.ChapterTitle,
		Glossary:       request.Glossary,
		Segments:       segmentsPayload(request.Segments),
	}, "", "  ")
	if err != nil {
		return TranslateResult{}, pkgerrors.Wrap(err, "inkos/translation: could not encode the request")
	}

	response, err := m.Client.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: translatePrompt},
		{Role: llm.RoleUser, Content: string(payload)},
	}, llm.Options{MaxTokens: m.maxTokens()}, nil)
	if err != nil {
		return TranslateResult{}, pkgerrors.Wrap(err, "inkos/translation: the translation call failed")
	}

	return ParseTranslateResponse(response.Content)
}

// segmentsPayload renders the segments of a request.
func segmentsPayload(segments []Segment) []struct {
	Index  int    `json:"index"`
	Source string `json:"source"`
} {
	payload := make([]struct {
		Index  int    `json:"index"`
		Source string `json:"source"`
	}, 0, len(segments))

	for _, segment := range segments {
		payload = append(payload, struct {
			Index  int    `json:"index"`
			Source string `json:"source"`
		}{Index: segment.Index, Source: segment.Source})
	}

	return payload
}

// HasReviewer reports whether the port can review a chapter.
//
// It is always true here: the LLM-backed port has a reviewer.
func (*LLMModel) HasReviewer() bool { return true }

// ReviewChapter reviews a finished chapter.
//
// It answers a review with no findings rather than an error: a chapter with no
// problems is a PASS, and an error would fail the whole run over a clean
// chapter.
func (m *LLMModel) ReviewChapter(ctx context.Context, request ReviewRequest) (ReviewResult, error) {
	if m.Client == nil {
		return ReviewResult{}, ErrNoModel
	}

	payload, err := json.MarshalIndent(struct {
		SourceLanguage     string         `json:"source_language"`
		TargetLanguage     string         `json:"target_language"`
		ChapterTitle       string         `json:"chapter_title"`
		SourceChapterTitle string         `json:"source_chapter_title"`
		Glossary           []GlossaryTerm `json:"glossary,omitempty"`
		Segments           []Segment      `json:"segments"`
	}{
		SourceLanguage:     request.SourceLanguage,
		TargetLanguage:     request.TargetLanguage,
		ChapterTitle:       request.ChapterTitle,
		SourceChapterTitle: request.SourceChapterTitle,
		Glossary:           request.Glossary,
		Segments:           request.Segments,
	}, "", "  ")
	if err != nil {
		return ReviewResult{}, pkgerrors.Wrap(err, "inkos/translation: could not encode the review request")
	}

	response, err := m.Client.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: reviewPrompt},
		{Role: llm.RoleUser, Content: string(payload)},
	}, llm.Options{MaxTokens: m.maxTokens()}, nil)
	if err != nil {
		return ReviewResult{}, pkgerrors.Wrap(err, "inkos/translation: the review call failed")
	}

	return ParseReviewResponse(response.Content)
}

// maxTokens returns the answer ceiling.
func (m *LLMModel) maxTokens() int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}

	return 8192
}

// reviewResponse is the JSON shape the reviewer is asked for.
type reviewResponse struct {
	Summary      string `json:"summary"`
	Observations []struct {
		Code     string   `json:"code"`
		Summary  string   `json:"summary"`
		Evidence []string `json:"evidence"`
	} `json:"observations"`
}

// ParseReviewResponse decodes the reviewer's answer.
//
// A malformed answer is an ERROR: a review that cannot be read is not a review
// that found nothing, and reporting "no problems" for an answer nobody could
// parse is how a broken translation ships.
func ParseReviewResponse(content string) (ReviewResult, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return ReviewResult{}, ErrEmptyResponse
	}

	var parsed reviewResponse
	if err := json.Unmarshal([]byte(stripCodeFence(trimmed)), &parsed); err != nil {
		return ReviewResult{}, ErrMalformedResponse
	}

	result := ReviewResult{Summary: strings.TrimSpace(parsed.Summary)}

	for _, observation := range parsed.Observations {
		evidence := make([]string, 0, len(observation.Evidence))
		for _, item := range observation.Evidence {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				evidence = append(evidence, trimmed)
			}
		}

		result.Observations = append(result.Observations, Observation{
			Code:     strings.TrimSpace(observation.Code),
			Summary:  strings.TrimSpace(observation.Summary),
			Evidence: evidence,
		})
	}

	return result, nil
}
