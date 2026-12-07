// Package pipeline runs the writing pipeline.
//
// # The order is the design
//
// Upstream's runner (`packages/core/src/pipeline/runner.ts`) sequences:
//
//	Architect → Planner → Composer → Writer → Settler → Auditor → Reviser
//
// That order is a DEPENDENCY CHAIN, not a preference, and each link exists for a
// reason:
//
//	Architect  builds the foundation (rules, outline, roles) once per book.
//	Planner    decides what this chapter must accomplish, given the foundation and
//	           the current truth.
//	Composer   turns the plan into the brief the writer drafts from.
//	Writer     drafts the prose.
//	Settler    reads the draft and proposes the state PATCH it implies.
//	Auditor    reviews the draft against the settled truth for continuity.
//	Reviser    rewrites the draft in response to the audit.
//
// The settler runs BEFORE the auditor because the auditor must judge the draft
// against the state the draft actually created, not the state it inherited.
//
// # The patch-only rule at the pipeline level
//
// No stage may write truth. The settler returns a `state.RuntimeStateDelta` and
// the runner validates and applies it through `state.ApplyDelta` — the same
// function the HTTP adapter calls. A stage has no other handle on the book, which
// is what makes "an LLM cannot rewrite the world" true here rather than a hope.
//
// # Where prompts live
//
// This port carries the ORCHESTRATION faithfully and the prompts minimally: each
// stage sends a declared instruction plus the machine-readable contract it must
// answer in. Upstream's prompt prose (`planner-prompts.ts`, `writer-prompts.ts`,
// `settler-prompts.ts`) is thousands of lines of writing craft; it is deliberately
// NOT invented here. A deployment supplies its own prompt text through the stage
// configuration, and the CONTRACT — the JSON shape the core validates — is what
// this package guarantees.
package pipeline

import (
	"context"
	"time"

	"github.com/incurl/riff/pb/inkos/core/llm"
	"github.com/incurl/riff/pb/inkos/core/state"
)

// Stage identifies one step of the pipeline.
type Stage string

// The stages, in pipeline order.
const (
	StageArchitect Stage = "architect"
	StagePlanner   Stage = "planner"
	StageComposer  Stage = "composer"
	StageWriter    Stage = "writer"
	StageSettler   Stage = "settler"
	StageAuditor   Stage = "auditor"
	StageReviser   Stage = "reviser"
)

// StageOrder is the one legal execution order.
//
// It is a slice rather than a comment so the runner can enforce it: a stage that
// runs out of order is a bug that produces subtly wrong books (a plan built on a
// stale truth reads perfectly well), and it is invisible in a passing test suite
// unless the order itself is asserted.
var StageOrder = []Stage{
	StageArchitect, StagePlanner, StageComposer, StageWriter,
	StageSettler, StageAuditor, StageReviser,
}

// Request is one chapter's commission.
type Request struct {
	// BookID names the book folder.
	BookID string
	// Chapter is the chapter being written. It must be exactly one past the last
	// applied chapter, or the settler's patch will be refused as a gap.
	Chapter int
	// Brief is the author's direction for this chapter.
	Brief string
	// TargetWords bounds the draft, as a hint to the model.
	TargetWords int
	// StyleGuide is the operational guide a reference's style analysis produced,
	// already rendered for a writer to read (see style.Fingerprint.Format).
	//
	// It is a GUIDE, not the source: it carries transferable instructions
	// ("keep the narrator close to the body's sensations") and none of the
	// reference's own names, wording or scene order. That is the whole point of
	// analysing a style rather than pasting the reference into the prompt — a
	// writer handed the source writes a costume, and a writer handed the
	// instructions writes its own prose.
	//
	// Empty means "no reference", which is a valid way to write a book.
	StyleGuide string
}

// Input is what a stage receives.
//
// It is a value, not a pointer, so a stage cannot mutate what the next one sees by
// accident: `Artifacts` is copied into the next input by the runner.
type Input struct {
	Request Request
	// Chapter is the truth as loaded BEFORE this chapter, which is what every
	// stage must reason from.
	Chapter state.Snapshot
	// Artifacts are the outputs of the stages that already ran, keyed by stage.
	Artifacts map[Stage]Output
	// RevisionRound is 0 for the first pass and counts up during revision.
	RevisionRound int
	// Observations are the auditor's findings for the current draft.
	Observations []string
	// Progress receives the model's streaming counters for this stage. It may be
	// nil, and it must not block: it is called once per streamed delta.
	Progress llm.ProgressFunc
}

// Output is what a stage produces.
//
// A stage that drafts returns Text. The settler returns a Delta. The auditor
// returns Observations. Nothing else may carry truth.
type Output struct {
	// Text is prose or a structured answer the stage produced.
	Text string
	// Delta is the patch the settler proposes. Only the settler sets it.
	Delta *state.RuntimeStateDelta
	// Observations are the auditor's findings for the draft it read.
	Observations []string
	// BlocksSettlement marks an observation the runner must not settle over.
	BlocksSettlement bool
	// Usage is what the call cost, when the stage reports it.
	Usage Usage
}

// Usage is the token accounting a run totals up.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
}

// Add accumulates another usage.
func (u Usage) Add(other Usage) Usage {
	return Usage{
		PromptTokens:     u.PromptTokens + other.PromptTokens,
		CompletionTokens: u.CompletionTokens + other.CompletionTokens,
	}
}

// StageRunner is one stage.
//
// Implementations receive a context so a cancelled request stops the pipeline
// between (and, where the client supports it, during) model calls.
type StageRunner interface {
	// Name reports which stage this is.
	Name() Stage
	// Run performs the stage.
	Run(ctx context.Context, input Input) (Output, error)
}

// NameOf returns a stage runner's name, tolerating a nil runner.
func NameOf(runner StageRunner) Stage {
	if runner == nil {
		return ""
	}
	return runner.Name()
}

// EventKind names what a progress event reports.
type EventKind string

// The events a run emits.
//
// They are coarse on purpose: a client needs to know which stage is running, how
// much text has arrived, and whether the chapter landed. Anything finer would be a
// log stream, and a log stream is what the operational row is for.
const (
	// EventStageStarted fires when a stage begins.
	EventStageStarted EventKind = "stage.started"
	// EventStageProgress carries the streaming character count for a stage.
	EventStageProgress EventKind = "stage.progress"
	// EventStageFinished fires when a stage returns.
	EventStageFinished EventKind = "stage.finished"
	// EventRunFinished fires when the chapter is settled and written.
	EventRunFinished EventKind = "run.finished"
	// EventRunFailed fires when the run stops: a model error, a refused patch, a
	// cancelled context.
	EventRunFailed EventKind = "run.failed"
)

// Event is one progress report from a run.
//
// It carries NO STORY TEXT. A progress stream is unauthenticated-by-assumption in
// most clients (an EventSource cannot set a header), and the author's draft is the
// most private thing this module holds — so the events describe activity, and the
// text is fetched from the authenticated endpoints.
type Event struct {
	Kind  EventKind
	Stage Stage
	// Chapter is the chapter the run is writing.
	Chapter int
	// ElapsedMS is how long the stage (or the run) has been going.
	ElapsedMS int64
	// TotalChars and ChineseChars are the streaming counters when the stage reports
	// them. They are counts, never content.
	TotalChars   int
	ChineseChars int
	// Message is a short, non-prose explanation for a failure.
	Message string
	// At is when the event happened.
	At time.Time
}

// Observer receives a run's events.
//
// It is called from the goroutine running the pipeline and MUST NOT BLOCK: a slow
// observer would pace the model, which is the opposite of what a progress stream is
// for. Implementations drop rather than wait — see the adapter's broker.
type Observer func(Event)

// emit reports an event, tolerating a nil observer.
func emit(observer Observer, event Event) {
	if observer == nil {
		return
	}

	if event.At.IsZero() {
		event.At = time.Now()
	}

	observer(event)
}
