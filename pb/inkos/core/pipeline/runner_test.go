package pipeline

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/inkos/core/state"
)

// fakeStage is a stage whose behaviour the test supplies.
type fakeStage struct {
	name string
	run  func(ctx context.Context, input Input) (Output, error)
}

// Name implements StageRunner.
func (f *fakeStage) Name() Stage { return Stage(f.name) }

// Run implements StageRunner.
func (f *fakeStage) Run(ctx context.Context, input Input) (Output, error) {
	if f.run == nil {
		return Output{Text: "text from " + f.name}, nil
	}
	return f.run(ctx, input)
}

// newBook returns a store holding a fresh chapter-0 book.
func newBook(t *testing.T) *state.Store {
	t.Helper()

	store := state.NewStore(t.TempDir())
	if _, err := store.CreateInitial(state.LanguageEN, nil); err != nil {
		t.Fatalf("create: %v", err)
	}

	return store
}

// testDelta is the patch the fake settler proposes.
func testDelta() *state.RuntimeStateDelta {
	return &state.RuntimeStateDelta{
		Chapter: 1,
		FactOps: state.StateFactOps{
			Upsert: []state.StateFactInput{{Subject: "Alice", Predicate: "trusts", Object: "Bob"}},
			Expire: []state.StateFactSelector{},
		},
		HookOps:           state.HookOps{Upsert: []state.HookRecord{}, Mention: []string{}, Resolve: []string{}, Defer: []string{}},
		NewHookCandidates: []state.NewHookCandidate{},
		ChapterSummary: &state.ChapterSummaryRow{
			Chapter: 1, Title: "The Road Begins", Characters: "Alice",
			Events: "she leaves", StateChanges: "trusts Bob",
			HookActivity: "none", Mood: "hopeful", ChapterType: "opening",
		},
	}
}

// recordingStages returns the four required stages, appending each call to `called`.
func recordingStages(called *[]Stage, mutex *sync.Mutex) []StageRunner {
	record := func(stage Stage) func(context.Context, Input) (Output, error) {
		return func(_ context.Context, _ Input) (Output, error) {
			mutex.Lock()
			*called = append(*called, stage)
			mutex.Unlock()
			return Output{Text: "text from " + string(stage)}, nil
		}
	}

	return []StageRunner{
		&fakeStage{name: string(StagePlanner), run: record(StagePlanner)},
		&fakeStage{name: string(StageComposer), run: record(StageComposer)},
		&fakeStage{name: string(StageWriter), run: func(_ context.Context, _ Input) (Output, error) {
			mutex.Lock()
			*called = append(*called, StageWriter)
			mutex.Unlock()
			return Output{
				Text:  "The road began at dawn.",
				Usage: Usage{PromptTokens: 10, CompletionTokens: 5},
			}, nil
		}},
		&fakeStage{name: string(StageSettler), run: func(_ context.Context, _ Input) (Output, error) {
			mutex.Lock()
			*called = append(*called, StageSettler)
			mutex.Unlock()
			return Output{Delta: testDelta()}, nil
		}},
	}
}

// replaceStage swaps a stage in a slice by name.
func replaceStage(stages []StageRunner, replacement StageRunner) []StageRunner {
	out := make([]StageRunner, 0, len(stages))
	for _, stage := range stages {
		if stage.Name() == replacement.Name() {
			out = append(out, replacement)
			continue
		}
		out = append(out, stage)
	}
	return out
}

// TestNew_RefusesAMisconfiguredRunner pins the construction guards: a wiring mistake
// becomes a startup error rather than a chapter that silently skipped a step.
func TestNew_RefusesAMisconfiguredRunner(t *testing.T) {
	store := newBook(t)
	writer := &fakeStage{name: string(StageWriter)}

	t.Run("an unknown stage", func(t *testing.T) {
		_, err := New(store, Options{}, &fakeStage{name: "editor"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a pipeline stage")
	})

	t.Run("a duplicate stage", func(t *testing.T) {
		_, err := New(store, Options{}, writer, writer)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "registered twice")
	})

	t.Run("a missing drafting stage", func(t *testing.T) {
		_, err := New(store, Options{}, writer)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "required")
	})
}

// TestRunChapter_RunsTheStagesInTheDeclaredOrder pins the invariant that a passing
// suite cannot infer: a plan built on stale truth reads perfectly well, so the ORDER
// has to be asserted rather than assumed.
func TestRunChapter_RunsTheStagesInTheDeclaredOrder(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	runner, err := New(store, Options{}, recordingStages(&called, &mutex)...)
	require.NoError(t, err)

	_, err = runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.NoError(t, err)

	assert.Equal(t, []Stage{StagePlanner, StageComposer, StageWriter, StageSettler}, called,
		"the stages must run in the declared order")
}

// TestRunChapter_RefusesAGapBeforeCallingAModel pins that a wrong chapter number is
// caught up front: it must not spend tokens before failing.
func TestRunChapter_RefusesAGapBeforeCallingAModel(t *testing.T) {
	store := newBook(t)

	var calls atomic.Int32
	var mutex sync.Mutex

	stages := make([]StageRunner, 0, 4)
	for _, stage := range recordingStages(&[]Stage{}, &mutex) {
		inner := stage
		stages = append(stages, &fakeStage{name: string(inner.Name()), run: func(ctx context.Context, input Input) (Output, error) {
			calls.Add(1)
			return inner.Run(ctx, input)
		}})
	}

	runner, err := New(store, Options{}, stages...)
	require.NoError(t, err)

	_, err = runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 3})
	require.Error(t, err)

	var deltaErr *state.DeltaError
	require.True(t, errors.As(err, &deltaErr), "expected a DeltaError, got %T: %v", err, err)
	assert.Equal(t, state.CodeStateProjectionGap, deltaErr.Code)
	assert.Equal(t, int32(0), calls.Load(), "no model may be called for a chapter that cannot follow")
}

// TestRunChapter_AppliesTheSettlersPatch pins the write path: the settler's patch
// reaches the TRUTH FILES, and the result reports the settled snapshot.
func TestRunChapter_AppliesTheSettlersPatch(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	runner, err := New(store, Options{}, recordingStages(&called, &mutex)...)
	require.NoError(t, err)

	result, err := runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.NoError(t, err)

	assert.Equal(t, 1, result.Snapshot.Manifest.LastAppliedChapter)
	assert.Equal(t, "The road began at dawn.", result.Content)
	assert.Equal(t, 15, result.Usage.PromptTokens+result.Usage.CompletionTokens,
		"the run must total each stage's usage")

	// The truth on disk, not merely the in-memory result.
	reloaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, 1, reloaded.Manifest.LastAppliedChapter)
	require.Len(t, reloaded.CurrentState.Facts, 1)
	assert.Equal(t, "Bob", reloaded.CurrentState.Facts[0].Object)
	assert.Len(t, reloaded.ChapterSummaries.Rows, 1)
}

// TestRunChapter_TakesTheSnapshotBeforeGenerating pins the rollback point: even a
// run that fails leaves the book recoverable.
func TestRunChapter_TakesTheSnapshotBeforeGenerating(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	stages := recordingStages(&called, &mutex)
	stages = replaceStage(stages, &fakeStage{name: string(StageWriter), run: func(context.Context, Input) (Output, error) {
		return Output{}, errors.New("the model went away")
	}})

	runner, err := New(store, Options{}, stages...)
	require.NoError(t, err)

	_, err = runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.Error(t, err)

	snapshot, snapshotErr := store.LoadAtChapter(1)
	require.NoError(t, snapshotErr, "the rollback point must exist after a failed run")
	assert.Equal(t, 0, snapshot.Manifest.LastAppliedChapter)
}

// TestRunChapter_ACancelledRunStops pins context propagation: a cancelled request
// must not keep generating.
func TestRunChapter_ACancelledRunStops(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancelled before the first stage

	runner, err := New(store, Options{}, recordingStages(&called, &mutex)...)
	require.NoError(t, err)

	_, err = runner.RunChapter(ctx, Request{BookID: "b", Chapter: 1})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, called, "no stage may run under a cancelled context")
}

// TestRunChapter_ABlockingAuditRevisesAndReSettles pins the revision loop, including
// the RE-SETTLE: a revised draft implies a different patch, and applying it to an
// already-settled chapter is precisely what allowReapply is for.
func TestRunChapter_ABlockingAuditRevisesAndReSettles(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	stages := recordingStages(&called, &mutex)

	var auditRuns atomic.Int32
	stages = append(stages, &fakeStage{name: string(StageAuditor), run: func(context.Context, Input) (Output, error) {
		if auditRuns.Add(1) == 1 {
			return Output{Observations: []string{"Bob behaves out of character"}, BlocksSettlement: true}, nil
		}
		return Output{Observations: []string{}}, nil
	}})

	stages = append(stages, &fakeStage{name: string(StageReviser), run: func(_ context.Context, input Input) (Output, error) {
		require.Equal(t, 1, input.RevisionRound)
		require.Equal(t, []string{"Bob behaves out of character"}, input.Observations)
		require.Equal(t, 1, input.Chapter.Manifest.LastAppliedChapter,
			"the reviser must see the SETTLED truth")
		return Output{Text: "The road began at dawn, quietly."}, nil
	}})

	runner, err := New(store, Options{MaxRevisionRounds: 2}, stages...)
	require.NoError(t, err)

	result, err := runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.NoError(t, err)

	assert.Equal(t, 1, result.RevisionRounds, "exactly one revision was needed")
	assert.Equal(t, "The road began at dawn, quietly.", result.Content)

	// The re-settle applied without a backwards-chapter refusal.
	reloaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, 1, reloaded.Manifest.LastAppliedChapter)
	assert.Len(t, reloaded.ChapterSummaries.Rows, 1, "a reapply REPLACES the summary row")
}

// TestRunChapter_ASettlerWithoutAPatchIsRefused pins that prose instead of a patch is
// an error: writing an empty settle would leave the truth silently stale.
func TestRunChapter_ASettlerWithoutAPatchIsRefused(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	stages := recordingStages(&called, &mutex)
	stages = replaceStage(stages, &fakeStage{name: string(StageSettler), run: func(context.Context, Input) (Output, error) {
		return Output{Text: "I think Alice trusts Bob now."}, nil
	}})

	runner, err := New(store, Options{}, stages...)
	require.NoError(t, err)

	_, err = runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no state patch")
}

// TestRunChapter_ReportsItsProgress pins the observer seam: the stages a run enters
// and the finish are what a progress stream is made of.
func TestRunChapter_ReportsItsProgress(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	collected := make([]Event, 0, 16)
	collector := func(event Event) {
		mutex.Lock()
		collected = append(collected, event)
		mutex.Unlock()
	}

	runner, err := New(store, Options{Observer: collector}, recordingStages(&called, &mutex)...)
	require.NoError(t, err)

	_, err = runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.NoError(t, err)

	stagesStarted := make([]Stage, 0, 4)
	sawFinished := false

	for _, event := range collected {
		assert.Equal(t, 1, event.Chapter)
		assert.False(t, event.At.IsZero(), "every event carries a time")

		switch event.Kind {
		case EventStageStarted:
			stagesStarted = append(stagesStarted, event.Stage)
		case EventRunFinished:
			sawFinished = true
		default:
			// Progress and stage-finished events carry counters; nothing to assert here.
		}
	}

	assert.Equal(t, []Stage{StagePlanner, StageComposer, StageWriter}, stagesStarted,
		"every drafting stage must announce itself, in order")
	assert.True(t, sawFinished, "the run must report that it finished")
}

// TestRunChapter_AFailureIsReported pins that a failed run tells the observer rather
// than only returning: a stream that simply stops is indistinguishable from a hang.
func TestRunChapter_AFailureIsReported(t *testing.T) {
	store := newBook(t)

	var called []Stage
	var mutex sync.Mutex

	stages := recordingStages(&called, &mutex)
	stages = replaceStage(stages, &fakeStage{name: string(StageWriter), run: func(context.Context, Input) (Output, error) {
		return Output{}, errors.New("the model went away")
	}})

	var failure *Event
	collector := func(event Event) {
		if event.Kind == EventRunFailed {
			copyOfEvent := event
			failure = &copyOfEvent
		}
	}

	runner, err := New(store, Options{Observer: collector}, stages...)
	require.NoError(t, err)

	_, err = runner.RunChapter(context.Background(), Request{BookID: "b", Chapter: 1})
	require.Error(t, err)

	require.NotNil(t, failure, "a failed run must emit run.failed")
	assert.Equal(t, StageWriter, failure.Stage)
	assert.Contains(t, failure.Message, "the model went away")
}
