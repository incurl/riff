package pipeline

import (
	"context"
	"fmt"
	"time"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/llm"

	"github.com/incurl/riff/pb/inkos/core/state"
)

// Options configures a runner.
type Options struct {
	// MaxRevisionRounds bounds the auditor→reviser cycle. Zero means one: audit,
	// revise at most once. A pipeline that loops until the auditor is happy can run
	// forever, and an auditor that is never satisfied is a plausible failure mode.
	MaxRevisionRounds int
	// RunArchitectForEveryChapter rebuilds the foundation per chapter. Off by
	// default: the foundation is per BOOK, and re-deriving it every chapter would
	// drift the rules under the author.
	RunArchitectForEveryChapter bool

	// Observer receives the run's progress events. It may be nil, and it must not
	// block: it is called from the pipeline goroutine, once per streamed delta.
	Observer Observer
}

// Result is what one chapter produced.
type Result struct {
	// Chapter is the chapter number written.
	Chapter int
	// Content is the accepted draft.
	Content string
	// Observations are the final audit findings, blocking or not.
	Observations []string
	// Snapshot is the truth AFTER the chapter was settled.
	Snapshot state.Snapshot
	// Usage is the token total across every stage.
	Usage Usage
	// RevisionRounds is how many audit→revise cycles ran.
	RevisionRounds int
}

// Runner executes the staged pipeline.
type Runner struct {
	stages  map[Stage]StageRunner
	order   []Stage
	store   *state.Store
	options Options
}

// New validates and assembles a runner.
//
// # Why registration is validated at construction
//
// A stage registered twice, or one named after a stage that is not in StageOrder, is
// a wiring mistake that would otherwise surface as a chapter that quietly skipped a
// step. Refusing at construction makes it a startup error — the same rule the MCP
// catalog applies to duplicate tool names.
func New(store *state.Store, options Options, stages ...StageRunner) (*Runner, error) {
	if store == nil {
		return nil, pkgerrors.Errorf("inkos/pipeline: a state store is required")
	}
	if options.MaxRevisionRounds < 0 {
		return nil, pkgerrors.Errorf("inkos/pipeline: MaxRevisionRounds cannot be negative")
	}

	registered := make(map[Stage]StageRunner, len(stages))
	for _, stage := range stages {
		if stage == nil {
			return nil, pkgerrors.Errorf("inkos/pipeline: a nil stage was registered")
		}

		name := stage.Name()
		if !isKnownStage(name) {
			return nil, pkgerrors.Errorf("inkos/pipeline: %q is not a pipeline stage", name)
		}
		if _, duplicate := registered[name]; duplicate {
			return nil, pkgerrors.Errorf("inkos/pipeline: stage %q was registered twice", name)
		}

		registered[name] = stage
	}

	// The execution order is the DECLARED one, filtered to what was registered.
	order := make([]Stage, 0, len(StageOrder))
	for _, stage := range StageOrder {
		if _, ok := registered[stage]; ok {
			order = append(order, stage)
		}
	}

	// The four drafting stages are the ones a chapter cannot be produced without.
	for _, required := range []Stage{StagePlanner, StageComposer, StageWriter, StageSettler} {
		if _, ok := registered[required]; !ok {
			return nil, pkgerrors.Errorf("inkos/pipeline: the %q stage is required", required)
		}
	}

	return &Runner{stages: registered, order: order, store: store, options: options}, nil
}

// isKnownStage reports whether a name is one of the declared stages.
func isKnownStage(name Stage) bool {
	for _, stage := range StageOrder {
		if stage == name {
			return true
		}
	}
	return false
}

// RunChapter writes one chapter.
//
// # The sequence, and why each step is where it is
//
//  1. Load the truth and refuse a gap. A chapter that does not follow the last
//     applied one would have its patch refused later anyway; failing here names the
//     problem before any model is called and before any money is spent.
//  2. Take the ROLLBACK SNAPSHOT before a single token is generated, so an
//     abandoned chapter is still recoverable even though no patch was applied.
//  3. Run the drafting stages in the declared order.
//  4. Settle: validate the proposed patch, apply it, persist atomically.
//  5. Audit; if the audit BLOCKS, revise and RE-SETTLE the same chapter — which is
//     exactly what `allowReapply` exists for.
//
// Every step checks the context, so a cancelled run stops between stages instead of
// finishing a chapter nobody is waiting for.
func (r *Runner) RunChapter(ctx context.Context, request Request) (Result, error) {
	if request.Chapter < 1 {
		return Result{}, pkgerrors.Errorf("inkos/pipeline: a chapter number is required")
	}

	current, err := r.store.Load()
	if err != nil {
		return Result{}, pkgerrors.Wrap(err, "inkos/pipeline: could not read the book")
	}

	if expected := current.Manifest.LastAppliedChapter + 1; request.Chapter != expected {
		return Result{}, &state.DeltaError{
			Code: state.CodeStateProjectionGap,
			Message: fmt.Sprintf("chapter %d cannot follow chapter %d",
				request.Chapter, current.Manifest.LastAppliedChapter),
			LastAppliedChapter:  current.Manifest.LastAppliedChapter,
			RequestedChapter:    request.Chapter,
			FirstPendingChapter: expected,
		}
	}

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	// The rollback point, taken before generation.
	if err := r.store.SaveSnapshot(request.Chapter, current); err != nil {
		return Result{}, pkgerrors.Wrap(err, "inkos/pipeline: could not take the snapshot")
	}

	runStarted := time.Now()
	result := Result{Chapter: request.Chapter}
	input := Input{
		Request:   request,
		Chapter:   current,
		Artifacts: make(map[Stage]Output, len(r.order)),
	}

	for _, stage := range r.order {
		// Settling and reviewing are orchestrated below, around the truth write.
		if stage == StageSettler || stage == StageAuditor || stage == StageReviser {
			continue
		}
		if !r.shouldRun(stage, request) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}

		stageInput := copyInput(input)
		stageInput.Progress = r.progressFor(stage, request.Chapter)

		stageStarted := time.Now()
		emit(r.options.Observer, Event{Kind: EventStageStarted, Stage: stage, Chapter: request.Chapter})

		output, runErr := r.stages[stage].Run(ctx, stageInput)
		if runErr != nil {
			emit(r.options.Observer, Event{
				Kind: EventRunFailed, Stage: stage, Chapter: request.Chapter,
				ElapsedMS: time.Since(stageStarted).Milliseconds(), Message: runErr.Error(),
			})
			return result, pkgerrors.Wrapf(runErr, "inkos/pipeline: the %s stage failed", stage)
		}

		emit(r.options.Observer, Event{
			Kind: EventStageFinished, Stage: stage, Chapter: request.Chapter,
			ElapsedMS: time.Since(stageStarted).Milliseconds(),
		})

		input.Artifacts[stage] = output
		result.Usage = result.Usage.Add(output.Usage)
	}

	draft := input.Artifacts[StageWriter].Text
	if draft == "" {
		return result, pkgerrors.Errorf("inkos/pipeline: the writer produced no draft")
	}

	settled, observations, rounds, accepted, settleUsage, settleErr := r.settleAndReview(ctx, input, current, draft)
	result.Usage = result.Usage.Add(settleUsage)
	if settleErr != nil {
		emit(r.options.Observer, Event{
			Kind: EventRunFailed, Chapter: request.Chapter,
			ElapsedMS: time.Since(runStarted).Milliseconds(), Message: settleErr.Error(),
		})
		return result, settleErr
	}

	// The ACCEPTED draft: after a revision this is the revised text, and reporting
	// the original would claim the run produced something it did not.
	result.Content = accepted
	result.Observations = observations
	result.Snapshot = settled
	result.RevisionRounds = rounds

	emit(r.options.Observer, Event{
		Kind: EventRunFinished, Chapter: result.Chapter,
		ElapsedMS: time.Since(runStarted).Milliseconds(),
	})

	return result, nil
}

// shouldRun reports whether a stage applies to this chapter.
//
// The architect is per BOOK: it builds the foundation for chapter 1, and for a later
// chapter only when the caller asks explicitly.
func (r *Runner) shouldRun(stage Stage, request Request) bool {
	if _, registered := r.stages[stage]; !registered {
		return false
	}
	if stage == StageArchitect {
		return request.Chapter == 1 || r.options.RunArchitectForEveryChapter
	}
	return true
}

// copyInput copies the artifact map so a stage cannot mutate what the next one sees.
func copyInput(input Input) Input {
	copied := input
	copied.Artifacts = make(map[Stage]Output, len(input.Artifacts))
	for stage, output := range input.Artifacts {
		copied.Artifacts[stage] = output
	}
	return copied
}

// settleAndReview settles the draft, audits it, and revises while the audit blocks.
//
// # The re-settle is the subtle part
//
// A revision rewrites the draft, so the state patch that described the ORIGINAL
// draft is now wrong: new facts appear, old ones disappear. The runner therefore
// re-runs the settler over the revision and applies the new patch with
// `allowReapply` — the chapter number is already applied, so without that flag the
// reducer would refuse it as going backwards.
func (r *Runner) settleAndReview(
	ctx context.Context,
	input Input,
	baseline state.Snapshot,
	draft string,
) (state.Snapshot, []string, int, string, Usage, error) {
	settled, observations, blocking, usage, err := r.settleOnce(ctx, input, baseline, draft, false)
	if err != nil {
		return state.Snapshot{}, nil, 0, "", usage, err
	}

	maximumRounds := r.options.MaxRevisionRounds
	if maximumRounds == 0 {
		maximumRounds = 1
	}

	rounds := 0
	for blocking && rounds < maximumRounds {
		if _, registered := r.stages[StageReviser]; !registered {
			// No reviser configured: report the blocking audit rather than looping.
			break
		}
		if err := ctx.Err(); err != nil {
			return settled, observations, rounds, draft, usage, err
		}

		rounds++

		revisionInput := copyInput(input)
		revisionInput.RevisionRound = rounds
		revisionInput.Observations = observations
		// The reviser must see the SETTLED truth: it is rewriting a chapter whose
		// state has already moved.
		revisionInput.Chapter = settled

		revision, reviseErr := r.stages[StageReviser].Run(ctx, revisionInput)
		if reviseErr != nil {
			return settled, observations, rounds, draft, usage, pkgerrors.Wrap(reviseErr,
				"inkos/pipeline: the reviser stage failed")
		}
		if revision.Text == "" {
			return settled, observations, rounds, draft, usage, pkgerrors.Errorf(
				"inkos/pipeline: the reviser returned empty content")
		}

		var roundUsage Usage
		settled, observations, blocking, roundUsage, err = r.settleOnce(ctx, input, settled, revision.Text, true)
		usage = usage.Add(revision.Usage).Add(roundUsage)
		if err != nil {
			return settled, observations, rounds, draft, usage, err
		}

		// The revision is now the accepted draft.
		draft = revision.Text
	}

	return settled, observations, rounds, draft, usage, nil
}

// settleOnce runs the settler, applies its patch, and audits the result.
func (r *Runner) settleOnce(
	ctx context.Context,
	input Input,
	baseline state.Snapshot,
	draft string,
	allowReapply bool,
) (state.Snapshot, []string, bool, Usage, error) {
	settleInput := copyInput(input)
	settleInput.Chapter = baseline
	settleInput.Artifacts[StageWriter] = Output{Text: draft}

	settler, registered := r.stages[StageSettler]
	if !registered {
		return state.Snapshot{}, nil, false, Usage{}, pkgerrors.Errorf("inkos/pipeline: no settler is configured")
	}

	settled, settleErr := settler.Run(ctx, settleInput)
	if settleErr != nil {
		return state.Snapshot{}, nil, false, Usage{}, pkgerrors.Wrap(settleErr, "inkos/pipeline: the settler stage failed")
	}

	if settled.Delta == nil {
		// A chapter that changed nothing about the world is possible in principle and
		// suspicious in practice: it usually means the settler answered in prose
		// instead of the patch contract. Refusing is honest; writing an empty settle
		// would silently leave the truth stale.
		return state.Snapshot{}, nil, false, settled.Usage, pkgerrors.Errorf("inkos/pipeline: the settler produced no state patch")
	}

	usage := settled.Usage

	next, applyErr := state.ApplyDelta(baseline, *settled.Delta, allowReapply)
	if applyErr != nil {
		return state.Snapshot{}, nil, false, usage, applyErr
	}

	if err := r.store.Save(next); err != nil {
		return state.Snapshot{}, nil, false, usage, pkgerrors.Wrap(err, "inkos/pipeline: could not save the settled state")
	}

	// Audit against the SETTLED truth: the auditor must judge the draft against the
	// state the draft created.
	auditor, registered := r.stages[StageAuditor]
	if !registered {
		return next, nil, false, usage, nil
	}

	auditInput := copyInput(input)
	auditInput.Chapter = next
	auditInput.Artifacts[StageWriter] = Output{Text: draft}
	auditInput.Artifacts[StageSettler] = settled

	audit, auditErr := auditor.Run(ctx, auditInput)
	if auditErr != nil {
		return next, nil, false, usage, pkgerrors.Wrap(auditErr, "inkos/pipeline: the auditor stage failed")
	}

	return next, audit.Observations, audit.BlocksSettlement, usage.Add(audit.Usage), nil
}

// progressFor returns a sink that reports a stage's streaming counters.
//
// # It drops rather than waits
//
// The callback runs once per streamed delta, on the goroutine feeding the model. An
// observer that blocked would pace the generation, so the sink hands off to the
// observer and relies on the observer to be non-blocking — the adapter's broker is,
// by dropping.
func (r *Runner) progressFor(stage Stage, chapter int) llm.ProgressFunc {
	observer := r.options.Observer
	if observer == nil {
		return nil
	}

	return func(progress llm.Progress) {
		emit(observer, Event{
			Kind:         EventStageProgress,
			Stage:        stage,
			Chapter:      chapter,
			ElapsedMS:    progress.ElapsedMS,
			TotalChars:   progress.TotalChars,
			ChineseChars: progress.ChineseChars,
		})
	}
}
