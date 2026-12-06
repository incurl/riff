package state

import (
	"errors"
	"strings"
	"testing"
)

// newSnapshot returns a chapter-0 snapshot, the state before any chapter exists.
func newSnapshot(t *testing.T) Snapshot {
	t.Helper()

	return Snapshot{
		Manifest: Manifest{
			SchemaVersion:      SchemaVersion,
			Language:           LanguageZH,
			LastAppliedChapter: 0,
			ProjectionVersion:  1,
		},
		CurrentState:     CurrentStateState{Chapter: 0, Facts: []CurrentStateFact{}},
		Hooks:            HooksState{Hooks: []HookRecord{}},
		ChapterSummaries: ChapterSummariesState{Rows: []ChapterSummaryRow{}},
	}
}

// emptyDelta returns a delta for a chapter that changes nothing.
func emptyDelta(chapter int) RuntimeStateDelta {
	return RuntimeStateDelta{
		Chapter:           chapter,
		FactOps:           StateFactOps{Upsert: []StateFactInput{}, Expire: []StateFactSelector{}},
		HookOps:           HookOps{Upsert: []HookRecord{}, Mention: []string{}, Resolve: []string{}, Defer: []string{}},
		NewHookCandidates: []NewHookCandidate{},
	}
}

// TestApplyDelta_AGapIsRefused pins the projection-gap guard.
//
// Chapter 3 after chapter 0 means chapters 1 and 2 were written but never folded
// into state. Continuing would silently discard their facts, so it is a refusal
// with a code the recovery path can branch on — not a warning.
func TestApplyDelta_AGapIsRefused(t *testing.T) {
	_, err := ApplyDelta(newSnapshot(t), emptyDelta(3), false)
	if err == nil {
		t.Fatal("a skipped chapter must be refused")
	}

	var deltaErr *DeltaError
	if !errors.As(err, &deltaErr) {
		t.Fatalf("expected a DeltaError, got %T: %v", err, err)
	}

	if deltaErr.Code != CodeStateProjectionGap {
		t.Errorf("expected code %q, got %q", CodeStateProjectionGap, deltaErr.Code)
	}
	if deltaErr.LastAppliedChapter != 0 {
		t.Errorf("expected lastAppliedChapter 0, got %d", deltaErr.LastAppliedChapter)
	}
	if deltaErr.RequestedChapter != 3 {
		t.Errorf("expected requestedChapter 3, got %d", deltaErr.RequestedChapter)
	}
	if deltaErr.FirstPendingChapter != 1 {
		t.Errorf("expected firstPendingChapter 1, got %d", deltaErr.FirstPendingChapter)
	}
}

// TestApplyDelta_TheNextChapterIsAccepted is the other half: one past the last
// applied chapter is the normal case.
func TestApplyDelta_TheNextChapterIsAccepted(t *testing.T) {
	next, err := ApplyDelta(newSnapshot(t), emptyDelta(1), false)
	if err != nil {
		t.Fatalf("chapter 1 after chapter 0 must apply: %v", err)
	}
	if next.Manifest.LastAppliedChapter != 1 {
		t.Errorf("expected lastAppliedChapter 1, got %d", next.Manifest.LastAppliedChapter)
	}
	if next.CurrentState.Chapter != 1 {
		t.Errorf("expected currentState.chapter 1, got %d", next.CurrentState.Chapter)
	}
}

// TestApplyDelta_BackwardsIsRefusedUnlessReapplying pins both halves of the
// reapply rule.
func TestApplyDelta_BackwardsIsRefusedUnlessReapplying(t *testing.T) {
	atOne, err := ApplyDelta(newSnapshot(t), emptyDelta(1), false)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}

	if _, err := ApplyDelta(atOne, emptyDelta(1), false); err == nil {
		t.Fatal("re-applying chapter 1 without permission must be refused")
	}

	if _, err := ApplyDelta(atOne, emptyDelta(1), true); err != nil {
		t.Fatalf("re-applying chapter 1 with permission must be allowed: %v", err)
	}

	if _, err := ApplyDelta(atOne, emptyDelta(0), true); err == nil {
		t.Fatal("even a reapply must not go backwards")
	}
}

// TestApplyDelta_AnUpsertExpiresThePreviousValue pins what an upsert MEANS.
//
// "Alice trusts Bob" at chapter 2 must not leave "Alice trusts Carol" looking
// current. The old row stays in the file — it is history, with a validity window —
// but it stops being true in the chapter being applied.
func TestApplyDelta_AnUpsertExpiresThePreviousValue(t *testing.T) {
	chapterOne := emptyDelta(1)
	chapterOne.FactOps.Upsert = []StateFactInput{{Subject: "Alice", Predicate: "trusts", Object: "Carol"}}

	atOne, err := ApplyDelta(newSnapshot(t), chapterOne, false)
	if err != nil {
		t.Fatalf("chapter 1: %v", err)
	}

	chapterTwo := emptyDelta(2)
	chapterTwo.FactOps.Upsert = []StateFactInput{{Subject: "Alice", Predicate: "trusts", Object: "Bob"}}

	atTwo, err := ApplyDelta(atOne, chapterTwo, false)
	if err != nil {
		t.Fatalf("chapter 2: %v", err)
	}

	if len(atTwo.CurrentState.Facts) != 2 {
		t.Fatalf("expected the history to keep both rows, got %d", len(atTwo.CurrentState.Facts))
	}

	active := make([]string, 0, 2)
	for _, fact := range atTwo.CurrentState.Facts {
		if fact.ActiveAt(atTwo.CurrentState.Chapter) {
			active = append(active, fact.Object)
		}
	}

	if len(active) != 1 || active[0] != "Bob" {
		t.Fatalf("expected exactly one current fact, Bob; got %v", active)
	}

	// The lapsed row keeps a window, so the audit trail survives.
	for _, fact := range atTwo.CurrentState.Facts {
		if fact.Object != "Carol" {
			continue
		}
		if fact.ValidUntilChapter == nil {
			t.Fatal("the superseded fact must carry a validity window")
		}
		if *fact.ValidUntilChapter != 1 {
			t.Errorf("expected the superseded fact to end at chapter 1, got %d", *fact.ValidUntilChapter)
		}
	}
}

// TestApplyDelta_AnIdenticalUpsertAddsNoRow pins idempotence: re-stating the
// current truth is not news.
func TestApplyDelta_AnIdenticalUpsertAddsNoRow(t *testing.T) {
	delta := emptyDelta(1)
	delta.FactOps.Upsert = []StateFactInput{{Subject: "Alice", Predicate: "trusts", Object: "Bob"}}

	atOne, err := ApplyDelta(newSnapshot(t), delta, false)
	if err != nil {
		t.Fatalf("chapter 1: %v", err)
	}

	chapterTwo := emptyDelta(2)
	chapterTwo.FactOps.Upsert = []StateFactInput{{Subject: "Alice", Predicate: "trusts", Object: "Bob"}}

	atTwo, err := ApplyDelta(atOne, chapterTwo, false)
	if err != nil {
		t.Fatalf("chapter 2: %v", err)
	}

	if len(atTwo.CurrentState.Facts) != 1 {
		t.Fatalf("an identical upsert must not duplicate the row, got %d rows", len(atTwo.CurrentState.Facts))
	}
}

// TestApplyDelta_TheWithdrawalRules pins the three refusals around superseding a
// hook. They exist because withdrawing a promise is the one hook operation that
// rewrites history.
func TestApplyDelta_TheWithdrawalRules(t *testing.T) {
	open := HookRecord{
		HookID: "h1", StartChapter: 1, Type: "mystery", Status: HookStatusOpen,
		LastAdvancedChapter: 1, ExpectedPayoff: "the letter is read", Notes: "set up in the prologue",
	}

	base := newSnapshot(t)
	base.Hooks = HooksState{Hooks: []HookRecord{open}}

	t.Run("a withdrawal needs a reason", func(t *testing.T) {
		delta := emptyDelta(1)
		withdrawn := open
		withdrawn.Status = HookStatusSuperseded
		withdrawn.Notes = "   "
		delta.HookOps.Upsert = []HookRecord{withdrawn}

		_, err := ApplyDelta(base, delta, false)
		var deltaErr *DeltaError
		if !errors.As(err, &deltaErr) || deltaErr.Code != CodeHookWithdrawalReasonRequired {
			t.Fatalf("expected %q, got %v", CodeHookWithdrawalReasonRequired, err)
		}
	})

	t.Run("a resolved hook cannot be withdrawn", func(t *testing.T) {
		resolved := base
		paid := open
		paid.Status = HookStatusResolved
		resolved.Hooks = HooksState{Hooks: []HookRecord{paid}}

		delta := emptyDelta(1)
		withdrawn := paid
		withdrawn.Status = HookStatusSuperseded
		withdrawn.Notes = "changed my mind"
		delta.HookOps.Upsert = []HookRecord{withdrawn}

		_, err := ApplyDelta(resolved, delta, false)
		var deltaErr *DeltaError
		if !errors.As(err, &deltaErr) || deltaErr.Code != CodeHookResolvedHistory {
			t.Fatalf("expected %q, got %v", CodeHookResolvedHistory, err)
		}
	})

	t.Run("a superseded hook cannot be resolved", func(t *testing.T) {
		withdrawn := base
		gone := open
		gone.Status = HookStatusSuperseded
		gone.Notes = "dropped this thread"
		withdrawn.Hooks = HooksState{Hooks: []HookRecord{gone}}

		delta := emptyDelta(1)
		delta.HookOps.Resolve = []string{"h1"}

		_, err := ApplyDelta(withdrawn, delta, false)
		var deltaErr *DeltaError
		if !errors.As(err, &deltaErr) || deltaErr.Code != CodeHookSuperseded {
			t.Fatalf("expected %q, got %v", CodeHookSuperseded, err)
		}
	})

	t.Run("a withdrawal appends its reason to the notes", func(t *testing.T) {
		delta := emptyDelta(1)
		withdrawn := open
		withdrawn.Status = HookStatusSuperseded
		withdrawn.Notes = "the arc was cut"
		delta.HookOps.Upsert = []HookRecord{withdrawn}

		next, err := ApplyDelta(base, delta, false)
		if err != nil {
			t.Fatalf("a withdrawal with a reason must be accepted: %v", err)
		}

		if next.Hooks.Hooks[0].Status != HookStatusSuperseded {
			t.Fatalf("expected the hook to be superseded, got %q", next.Hooks.Hooks[0].Status)
		}
		if !strings.Contains(next.Hooks.Hooks[0].Notes, "set up in the prologue") {
			t.Errorf("the original notes must survive, got %q", next.Hooks.Hooks[0].Notes)
		}
		if !strings.Contains(next.Hooks.Hooks[0].Notes, "the arc was cut") {
			t.Errorf("the reason must be recorded, got %q", next.Hooks.Hooks[0].Notes)
		}
	})
}

// TestApplyDelta_ResolveAdvancesAndDeferDoesNot pins the asymmetry: paying a
// hook off moves it forward, postponing it does not.
func TestApplyDelta_ResolveAdvancesAndDeferDoesNot(t *testing.T) {
	hook := HookRecord{
		HookID: "h1", StartChapter: 1, Type: "mystery", Status: HookStatusOpen,
		LastAdvancedChapter: 1, ExpectedPayoff: "paid", Notes: "",
	}

	base := newSnapshot(t)
	base.Hooks = HooksState{Hooks: []HookRecord{hook}}

	resolved := emptyDelta(1)
	resolved.HookOps.Resolve = []string{"h1"}
	atOne, err := ApplyDelta(base, resolved, false)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if atOne.Hooks.Hooks[0].Status != HookStatusResolved {
		t.Fatalf("expected resolved, got %q", atOne.Hooks.Hooks[0].Status)
	}
	if atOne.Hooks.Hooks[0].LastAdvancedChapter != 1 {
		t.Errorf("resolving at chapter 1 must advance to 1, got %d", atOne.Hooks.Hooks[0].LastAdvancedChapter)
	}

	deferred := emptyDelta(1)
	deferred.HookOps.Defer = []string{"h1"}
	atOneDeferred, err := ApplyDelta(base, deferred, false)
	if err != nil {
		t.Fatalf("defer: %v", err)
	}
	if atOneDeferred.Hooks.Hooks[0].Status != HookStatusDeferred {
		t.Fatalf("expected deferred, got %q", atOneDeferred.Hooks.Hooks[0].Status)
	}
	if atOneDeferred.Hooks.Hooks[0].LastAdvancedChapter != 1 {
		t.Errorf("deferring must NOT advance the hook, got %d", atOneDeferred.Hooks.Hooks[0].LastAdvancedChapter)
	}
}

// TestApplyDelta_AnUnknownHookIsRefused pins that a delta cannot invent a hook by
// resolving one.
func TestApplyDelta_AnUnknownHookIsRefused(t *testing.T) {
	delta := emptyDelta(1)
	delta.HookOps.Resolve = []string{"never-seen"}

	if _, err := ApplyDelta(newSnapshot(t), delta, false); err == nil {
		t.Fatal("resolving an unknown hook must be refused")
	}
}

// TestApplyDelta_TheSummaryMustMatchItsChapter pins the two summary guards.
func TestApplyDelta_TheSummaryMustMatchItsChapter(t *testing.T) {
	delta := emptyDelta(2)
	delta.ChapterSummary = &ChapterSummaryRow{Chapter: 1, Title: "Wrong chapter"}

	base := newSnapshot(t)
	base.Manifest.LastAppliedChapter = 1
	base.CurrentState.Chapter = 1

	if _, err := ApplyDelta(base, delta, false); err == nil {
		t.Fatal("a summary naming another chapter must be refused")
	}
}

// TestApplyDelta_ADuplicateSummaryNeedsAReapply pins that a reapply REPLACES the
// row rather than appending a second one.
func TestApplyDelta_ADuplicateSummaryNeedsAReapply(t *testing.T) {
	base := newSnapshot(t)
	base.Manifest.LastAppliedChapter = 1
	base.CurrentState.Chapter = 1
	base.ChapterSummaries = ChapterSummariesState{Rows: []ChapterSummaryRow{{Chapter: 1, Title: "First draft"}}}

	delta := emptyDelta(1)
	delta.ChapterSummary = &ChapterSummaryRow{Chapter: 1, Title: "Second draft"}

	if _, err := ApplyDelta(base, delta, false); err == nil {
		t.Fatal("a duplicate summary without a reapply must be refused")
	}

	next, err := ApplyDelta(base, delta, true)
	if err != nil {
		t.Fatalf("a reapply must replace the row: %v", err)
	}
	if len(next.ChapterSummaries.Rows) != 1 {
		t.Fatalf("expected one row, got %d", len(next.ChapterSummaries.Rows))
	}
	if next.ChapterSummaries.Rows[0].Title != "Second draft" {
		t.Errorf("expected the replacement row, got %q", next.ChapterSummaries.Rows[0].Title)
	}
}
