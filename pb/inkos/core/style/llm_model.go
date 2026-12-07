package style

import (
	"context"
	"encoding/json"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/llm"
)

// LLMModel is a ModelPort backed by a model client.
type LLMModel struct {
	// Client is the model to call.
	Client llm.Client
	// MaxTokens bounds one answer. Zero means the default.
	MaxTokens int
}

// NewLLMModel returns a model port backed by a client.
func NewLLMModel(client llm.Client, maxTokens int) *LLMModel {
	return &LLMModel{Client: client, MaxTokens: maxTokens}
}

// analysePrompt is the system prompt for a style analysis.
//
// The prompt says the three things that matter: analyse the PROSE rather than
// the story, give instructions rather than descriptions, and anchor every claim
// to a short quote.
const analysePrompt = `You are analysing the STYLE of a reference text.

Report how the prose WORKS, not what the story is about.

Rules:
- Analyse the prose only: the prose's behaviour, not the plot, the characters
  or the world.
- Every trait is an INSTRUCTION a writer could follow ("prefer short
  declaratives after a long sentence"), not a description of what the prose
  does.
- Do NOT reuse the source's names, its distinctive wording, its scene order or
  its plot combinations. Report the CRAFT, not the content.
- Every trait must carry one or more "evidence" quotes copied VERBATIM from the
  text, and each quote must be SHORT. A long quote is the source, and it will be
  refused.
- If the text does not settle a dimension, leave it out rather than guessing.

Answer with JSON: an array of traits, and nothing else.
[{"dimension":"narrative_distance","instruction":"...","evidence":["..."]}]`

// Analyse proposes the traits the text supports.
func (m *LLMModel) Analyse(ctx context.Context, request AnalyseRequest) ([]Trait, error) {
	if m.Client == nil {
		return nil, ErrNoModel
	}

	payload, err := json.MarshalIndent(struct {
		Text       string   `json:"text"`
		Dimensions []string `json:"dimensions"`
	}{
		Text:       request.Text,
		Dimensions: request.Dimensions,
	}, "", "  ")
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/style: could not encode the request")
	}

	response, err := m.Client.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: analysePrompt},
		{Role: llm.RoleUser, Content: string(payload)},
	}, llm.Options{MaxTokens: m.maxTokens()}, nil)
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/style: the analysis call failed")
	}

	return DecodeTraits(response.Content)
}

// maxTokens returns the answer ceiling.
func (m *LLMModel) maxTokens() int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}

	return 8192
}
