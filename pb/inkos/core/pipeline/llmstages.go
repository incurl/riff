package pipeline

import (
	"context"
	"fmt"
	"strings"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/llm"
	"github.com/incurl/riff/pb/inkos/core/state"
)

// LLMStage is a stage backed by one model call.
//
// # The contract is the point
//
// Each stage sends an instruction (the stage's craft, which a deployment supplies)
// plus the material it must work from, and parses the answer into the Output shape
// the runner expects. For the settler that answer is a JSON PATCH — the only shape
// through which truth may change — and a settler whose answer does not decode is an
// error, never an empty patch.
type LLMStage struct {
	name         Stage
	client       llm.Client
	instructions string
	// compose builds the user message from the run's input.
	compose func(input Input) string
	// parse turns the model's answer into an Output.
	parse func(text string) (Output, error)
}

// Name implements StageRunner.
func (s *LLMStage) Name() Stage { return s.name }

// Run implements StageRunner.
func (s *LLMStage) Run(ctx context.Context, input Input) (Output, error) {
	response, err := s.client.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: s.instructions},
		{Role: llm.RoleUser, Content: s.compose(input)},
	}, llm.Options{}, input.Progress)
	if err != nil {
		return Output{}, err
	}

	output, err := s.parse(response.Content)
	if err != nil {
		return Output{}, err
	}

	output.Usage = Usage{
		PromptTokens:     response.Usage.PromptTokens,
		CompletionTokens: response.Usage.CompletionTokens,
	}

	return output, nil
}

// proseStage returns a stage whose answer is prose appended to the artifacts.
func proseStage(name Stage, client llm.Client, instructions string, compose func(Input) string) StageRunner {
	return &LLMStage{
		name:         name,
		client:       client,
		instructions: instructions,
		compose:      compose,
		parse: func(text string) (Output, error) {
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return Output{}, pkgerrors.Errorf("inkos/pipeline: the %s stage returned nothing", name)
			}
			return Output{Text: trimmed}, nil
		},
	}
}

// NewPlanner returns the planning stage.
//
// The plan says what the chapter must ACCOMPLISH: which promises it advances, which
// it defers, and what changes. It is deliberately not prose the reader will see.
func NewPlanner(client llm.Client, instructions string) StageRunner {
	if strings.TrimSpace(instructions) == "" {
		instructions = defaultPlannerInstruction
	}
	return proseStage(StagePlanner, client, instructions, func(input Input) string {
		return describeRun(input, "Plan chapter %d.")
	})
}

// NewComposer returns the brief stage: the plan turned into what the writer needs.
func NewComposer(client llm.Client, instructions string) StageRunner {
	if strings.TrimSpace(instructions) == "" {
		instructions = defaultComposerInstruction
	}
	return proseStage(StageComposer, client, instructions, func(input Input) string {
		return describeRun(input, "Compose the brief for chapter %d.") +
			"\n\n## Plan\n\n" + input.Artifacts[StagePlanner].Text
	})
}

// NewWriter returns the drafting stage.
func NewWriter(client llm.Client, instructions string) StageRunner {
	if strings.TrimSpace(instructions) == "" {
		instructions = defaultWriterInstruction
	}
	return proseStage(StageWriter, client, instructions, func(input Input) string {
		message := describeRun(input, "Write chapter %d.") +
			"\n\n## Plan\n\n" + input.Artifacts[StagePlanner].Text +
			"\n\n## Brief\n\n" + input.Artifacts[StageComposer].Text

		// The style guide goes AFTER the brief, because it governs HOW the chapter
		// is written and the brief says WHAT it must accomplish: a model reading
		// the guide first will bend the chapter's events towards its cadence.
		//
		// It carries no source text — the analysis refused to keep any — so this
		// cannot smuggle the reference in.
		if guide := strings.TrimSpace(input.Request.StyleGuide); guide != "" {
			message += "\n\n## Style guide\n\n" + guide
		}

		if input.Request.TargetWords > 0 {
			message += fmt.Sprintf("\n\nTarget length: about %d words.", input.Request.TargetWords)
		}
		if len(input.Observations) > 0 {
			message += "\n\n## Revision notes\n\n" + strings.Join(input.Observations, "\n")
		}

		return message
	})
}

// NewReviser returns the revision stage: it rewrites the draft against the audit.
func NewReviser(client llm.Client, instructions string) StageRunner {
	if strings.TrimSpace(instructions) == "" {
		instructions = defaultReviserInstruction
	}
	return proseStage(StageReviser, client, instructions, func(input Input) string {
		return describeRun(input, "Revise chapter %d.") +
			"\n\n## Draft\n\n" + input.Artifacts[StageWriter].Text +
			"\n\n## Continuity notes\n\n" + strings.Join(input.Observations, "\n")
	})
}

// NewSettler returns the settling stage: the only stage that produces a PATCH.
//
// # The answer is machine-checked
//
// The settler must answer with the delta JSON, and the answer is decoded STRICTLY
// (an unknown key is an error, like the state files themselves) and then validated
// against the delta contract before the runner ever applies it. A model that
// invents a field, or writes prose, or omits `chapter`, produces an error rather
// than a half-applied book.
//
// This is where "the LLM never mutates ground truth" stops being a slogan: the
// model's entire influence on truth is this one document, and the core checks it.
func NewSettler(client llm.Client, instructions string) StageRunner {
	if strings.TrimSpace(instructions) == "" {
		instructions = defaultSettlerInstruction
	}

	return &LLMStage{
		name:         StageSettler,
		client:       client,
		instructions: instructions,
		compose: func(input Input) string {
			return describeRun(input, "Settle chapter %d.") +
				"\n\n## Draft\n\n" + input.Artifacts[StageWriter].Text +
				"\n\n## Answer with the delta JSON only."
		},
		parse: func(text string) (Output, error) {
			delta, err := ParseDelta(text)
			if err != nil {
				return Output{}, err
			}
			return Output{Delta: delta}, nil
		},
	}
}

// ParseDelta decodes and validates a settler's answer.
//
// It is exported so the HTTP adapter's manual patch path and the pipeline share one
// parser: a patch accepted from one entry point must be accepted from the other.
func ParseDelta(answer string) (*state.RuntimeStateDelta, error) {
	cleaned := StripCodeFences(answer)
	if cleaned == "" {
		return nil, pkgerrors.New("inkos/pipeline: the settler answered nothing")
	}

	var delta state.RuntimeStateDelta
	if err := state.DecodeStrict([]byte(cleaned), &delta); err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/pipeline: the settler's patch does not decode")
	}

	if errs := state.ValidateDelta(delta); len(errs) > 0 {
		return nil, pkgerrors.Errorf("inkos/pipeline: the settler's patch is invalid: %s",
			strings.Join(errs, "; "))
	}

	return &delta, nil
}

// StripCodeFences removes a markdown code fence around a JSON answer.
//
// Models wrap JSON in ```json fences routinely. Sending the fences to the decoder
// would fail a perfectly good patch, so they are removed — and ONLY they: the text
// inside is left exactly as written, because "helpfully" repairing JSON is how a
// malformed patch becomes an accepted one.
func StripCodeFences(answer string) string {
	trimmed := strings.TrimSpace(answer)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}

	// Drop the opening fence and its language tag.
	if newline := strings.IndexByte(trimmed, '\n'); newline >= 0 {
		trimmed = trimmed[newline+1:]
	} else {
		return ""
	}

	if closing := strings.LastIndex(trimmed, "```"); closing >= 0 {
		trimmed = trimmed[:closing]
	}

	return strings.TrimSpace(trimmed)
}

// AuditorVerdict is the auditor's answer.
type AuditorVerdict struct {
	// Observations are the continuity findings, in the auditor's words.
	Observations []string `json:"observations"`
	// Blocking marks findings the runner must not settle over.
	Blocking bool `json:"blocking"`
}

// NewAuditor returns the continuity-audit stage.
//
// A verdict that does not decode is an error, not a clean bill of health: treating
// an unparseable audit as "no observations" would let a model's confusion pass for
// approval.
func NewAuditor(client llm.Client, instructions string) StageRunner {
	if strings.TrimSpace(instructions) == "" {
		instructions = defaultAuditorInstruction
	}

	return &LLMStage{
		name:         StageAuditor,
		client:       client,
		instructions: instructions,
		compose: func(input Input) string {
			return describeRun(input, "Audit chapter %d for continuity.") +
				"\n\n## Draft\n\n" + input.Artifacts[StageWriter].Text +
				"\n\n## Answer with the verdict JSON only."
		},
		parse: func(text string) (Output, error) {
			cleaned := StripCodeFences(text)

			var verdict AuditorVerdict
			if err := state.DecodeStrict([]byte(cleaned), &verdict); err != nil {
				return Output{}, pkgerrors.Wrap(err, "inkos/pipeline: the auditor's verdict does not decode")
			}

			return Output{Observations: verdict.Observations, BlocksSettlement: verdict.Blocking}, nil
		},
	}
}

// describeRun renders the material every stage works from.
//
// # Why the truth is rendered into the prompt
//
// The pipeline exists to keep the model consistent with the book, so the current
// facts, the open hooks and the recent summaries ARE the context. Rendering them
// from the snapshot (not from a summary the caller assembled) means every stage sees
// the same truth the runner validated.
func describeRun(input Input, instruction string) string {
	snapshot := input.Chapter

	var builder strings.Builder

	fmt.Fprintf(&builder, instruction, input.Request.Chapter)
	builder.WriteString("\n\n")

	if brief := strings.TrimSpace(input.Request.Brief); brief != "" {
		builder.WriteString("## Author's direction\n\n")
		builder.WriteString(brief)
		builder.WriteString("\n\n")
	}

	builder.WriteString("## Current state\n\n")
	builder.WriteString(state.RenderCurrentState(snapshot.CurrentState, snapshot.Manifest.Language))
	builder.WriteString("\n## Pending hooks\n\n")
	builder.WriteString(state.RenderHooks(snapshot.Hooks, snapshot.Manifest.Language))
	builder.WriteString("\n## Chapter summaries\n\n")
	builder.WriteString(state.RenderChapterSummaries(snapshot.ChapterSummaries, snapshot.Manifest.Language))

	return builder.String()
}

// The default instructions.
//
// They are deliberately SHORT: they state the stage's job and the shape of its
// answer, and nothing about craft. Upstream's prompt prose is thousands of lines on
// how to write, and reproducing it here would be inventing writing policy under the
// name of porting. A deployment supplies the craft through Options; these exist so a
// run works before anyone has configured one.
const (
	defaultPlannerInstruction = `You plan chapter %d of a novel. State what the chapter must accomplish: ` +
		`which pending hooks it advances or defers, what changes in the world, and how it opens and closes. ` +
		`Answer in prose. Do not write the chapter.`

	defaultComposerInstruction = `You turn a chapter plan into a brief a writer can draft from: ` +
		`the scene sequence, the point-of-view, the tense, the emotional arc, and the details that must appear. ` +
		`Answer in prose. Do not write the chapter.`

	defaultWriterInstruction = `You write chapter %d of a novel. Follow the brief. ` +
		`Keep continuity with the current state and the pending hooks. ` +
		`Answer with the chapter text only, with no preamble and no commentary.`

	defaultReviserInstruction = `You revise a chapter in response to continuity notes. ` +
		`Fix what the notes describe and preserve everything they do not. ` +
		`Answer with the complete revised chapter text only, with no preamble and no commentary.`

	defaultSettlerInstruction = `You read a chapter and describe how it changes the world. ` +
		`Answer with ONE JSON object and nothing else:

` + "`" + `{
` +
		"`" + `  "chapter": <the chapter number>,
` +
		"`" + `  "factOps": {"upsert": [{"subject": "", "predicate": "", "object": ""}], "expire": [{"subject": "", "predicate": ""}]},
` +
		"`" + `  "hookOps": {"upsert": [], "mention": [], "resolve": [], "defer": []},
` +
		"`" + `  "newHookCandidates": [],
` +
		"`" + `  "chapterSummary": {"chapter": 0, "title": "", "characters": "", "events": "", "stateChanges": "", "hookActivity": "", "mood": "", "chapterType": ""}
` +
		"`" + `}

` + `Report only what the chapter establishes. Do not invent facts it does not show.`

	defaultAuditorInstruction = `You review a chapter for continuity against the current state and the pending hooks. ` +
		`Answer with ONE JSON object and nothing else:

` + "`" + `{"observations": [""], "blocking": false}
` + "`" + `

` + `An observation is a specific inconsistency. "blocking" is true only when the chapter ` +
		`contradicts established truth and must be rewritten.`
)
