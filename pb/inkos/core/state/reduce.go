package state

import (
	"strings"

	pkgerrors "github.com/pkg/errors"
)

// The structured error codes the reducer raises.
//
// Upstream attaches them with `Object.assign(new Error(...), {code: …})`, and the
// recovery paths read the code rather than the message — so the codes are the
// contract and the messages are prose.
const (
	// CodeStateProjectionGap means a chapter was skipped: the delta's chapter is
	// more than one past the last applied one.
	CodeStateProjectionGap = "STATE_PROJECTION_GAP"
	// CodeHookSuperseded means an operation targets a hook that was withdrawn.
	CodeHookSuperseded = "HOOK_SUPERSEDED"
	// CodeHookResolvedHistory means a withdrawal targets a hook already paid off.
	CodeHookResolvedHistory = "HOOK_RESOLVED_HISTORY"
	// CodeHookWithdrawalReasonRequired means a withdrawal carries no reason.
	CodeHookWithdrawalReasonRequired = "HOOK_WITHDRAWAL_REASON_REQUIRED"
)

// DeltaError is a reducer refusal a caller may branch on.
type DeltaError struct {
	Code    string
	Message string

	// The projection-gap fields, carried so a caller can resume from the right
	// chapter without re-reading the manifest.
	LastAppliedChapter  int
	RequestedChapter    int
	FirstPendingChapter int
}

// Error implements error.
func (e *DeltaError) Error() string { return e.Message }

// ApplyDelta applies a patch to a snapshot and returns the next snapshot.
//
// # The patch-only invariant lives here
//
// This is the ONLY function that changes current state, hooks or summaries, and
// it takes a RuntimeStateDelta — never a whole snapshot from an agent. A stage
// wanting to rewrite the world would have to express it as upserts, expires and
// resolves, which is exactly the constraint upstream imposes.
//
// # The guards, in upstream's order
//
//  1. A gap (chapter more than one past the last applied) is a hard refusal: a
//     missing projection means the previous chapter's facts were never folded in,
//     and continuing would silently drop them.
//  2. Going backwards is refused unless the caller explicitly allows a reapply.
//  3. A summary row must match the delta's chapter, and must not already exist
//     unless reapplying.
//
// The result is validated before it is returned, so a caller cannot persist a
// snapshot that fails Validate.
func ApplyDelta(snapshot Snapshot, delta RuntimeStateDelta, allowReapply bool) (Snapshot, error) {
	if errs := ValidateDelta(delta); len(errs) > 0 {
		return Snapshot{}, pkgerrors.Errorf("inkos/state: invalid delta: %s", strings.Join(errs, "; "))
	}

	lastApplied := snapshot.Manifest.LastAppliedChapter

	if delta.Chapter > lastApplied+1 {
		return Snapshot{}, &DeltaError{
			Code:                CodeStateProjectionGap,
			Message:             "The previous chapter has no applied state projection.",
			LastAppliedChapter:  lastApplied,
			RequestedChapter:    delta.Chapter,
			FirstPendingChapter: lastApplied + 1,
		}
	}
	if allowReapply && delta.Chapter < lastApplied {
		return Snapshot{}, pkgerrors.Errorf("inkos/state: delta chapter %d goes backwards", delta.Chapter)
	}
	if !allowReapply && delta.Chapter <= lastApplied {
		return Snapshot{}, pkgerrors.Errorf("inkos/state: delta chapter %d goes backwards", delta.Chapter)
	}

	if delta.ChapterSummary != nil && delta.ChapterSummary.Chapter != delta.Chapter {
		return Snapshot{}, pkgerrors.Errorf(
			"inkos/state: chapter summary %d does not match delta chapter %d",
			delta.ChapterSummary.Chapter, delta.Chapter)
	}
	if delta.ChapterSummary != nil && !allowReapply {
		for _, row := range snapshot.ChapterSummaries.Rows {
			if row.Chapter == delta.ChapterSummary.Chapter {
				return Snapshot{}, pkgerrors.Errorf(
					"inkos/state: duplicate summary row for chapter %d", delta.ChapterSummary.Chapter)
			}
		}
	}

	hooks, err := applyHookOps(snapshot.Hooks, delta)
	if err != nil {
		return Snapshot{}, err
	}

	next := Snapshot{
		Manifest: Manifest{
			SchemaVersion:      snapshot.Manifest.SchemaVersion,
			Language:           snapshot.Manifest.Language,
			LastAppliedChapter: delta.Chapter,
			ProjectionVersion:  snapshot.Manifest.ProjectionVersion,
		},
		CurrentState:     applyFactOps(snapshot.CurrentState, delta),
		Hooks:            hooks,
		ChapterSummaries: applySummaryDelta(snapshot.ChapterSummaries, delta, allowReapply),
	}

	if issues := Validate(next); len(issues) > 0 {
		codes := make([]string, 0, len(issues))
		for _, issue := range issues {
			codes = append(codes, issue.Code+": "+issue.Message)
		}
		return Snapshot{}, pkgerrors.Errorf("inkos/state: %s", strings.Join(codes, "; "))
	}

	return next, nil
}

// applyHookOps folds the hook operations into the hook pool.
func applyHookOps(hooksState HooksState, delta RuntimeStateDelta) (HooksState, error) {
	byID := make(map[string]HookRecord, len(hooksState.Hooks))
	for _, hook := range hooksState.Hooks {
		byID[hook.HookID] = cloneHook(hook)
	}

	for _, hook := range delta.HookOps.Upsert {
		if existing, found := byID[hook.HookID]; found {
			merged, err := mergeHookRecord(existing, hook)
			if err != nil {
				return HooksState{}, err
			}
			byID[hook.HookID] = merged
			continue
		}
		byID[hook.HookID] = cloneHook(hook)
	}

	for _, hookID := range delta.HookOps.Resolve {
		existing, found := byID[hookID]
		if !found {
			return HooksState{}, pkgerrors.Errorf("inkos/state: cannot resolve unknown hook %s", hookID)
		}
		if existing.Status == HookStatusSuperseded {
			return HooksState{}, &DeltaError{
				Code:    CodeHookSuperseded,
				Message: "Cannot resolve superseded hook " + hookID,
			}
		}
		existing.Status = HookStatusResolved
		existing.LastAdvancedChapter = maxInt(existing.LastAdvancedChapter, delta.Chapter)
		byID[hookID] = existing
	}

	for _, hookID := range delta.HookOps.Defer {
		existing, found := byID[hookID]
		if !found {
			return HooksState{}, pkgerrors.Errorf("inkos/state: cannot defer unknown hook %s", hookID)
		}
		if existing.Status == HookStatusSuperseded {
			return HooksState{}, &DeltaError{
				Code:    CodeHookSuperseded,
				Message: "Cannot defer superseded hook " + hookID,
			}
		}
		// Postponing a promise is not evidence that its narrative advanced, so
		// LastAdvancedChapter is deliberately NOT bumped — upstream's comment says
		// the same thing.
		existing.Status = HookStatusDeferred
		byID[hookID] = existing
	}

	// The sort is total (hook ids are unique), so the file is byte-stable across
	// runs and across the two implementations.
	result := make([]HookRecord, 0, len(byID))
	for _, hook := range byID {
		result = append(result, hook)
	}
	sortHooks(result)

	return HooksState{Hooks: result}, nil
}

// mergeHookRecord merges an incoming hook over an existing one.
//
// Withdrawal is the delicate case: a resolved hook cannot be withdrawn (its
// promise was kept), and a withdrawal must state a reason, which is appended to
// the notes rather than replacing them — the history of why a hook was dropped is
// part of the book's record.
func mergeHookRecord(existing, incoming HookRecord) (HookRecord, error) {
	if existing.Status == HookStatusSuperseded {
		return existing, nil
	}

	if incoming.Status == HookStatusSuperseded {
		if existing.Status == HookStatusResolved {
			return HookRecord{}, &DeltaError{
				Code:    CodeHookResolvedHistory,
				Message: "Cannot withdraw resolved history " + existing.HookID,
			}
		}
		if strings.TrimSpace(incoming.Notes) == "" {
			return HookRecord{}, &DeltaError{
				Code:    CodeHookWithdrawalReasonRequired,
				Message: "Withdrawal authority is required for " + existing.HookID,
			}
		}
		merged := existing
		merged.Status = HookStatusSuperseded
		merged.Notes = strings.TrimSpace(existing.Notes + "\n" + strings.TrimSpace(incoming.Notes))
		return merged, nil
	}

	merged := existing
	merged.StartChapter = minInt(existing.StartChapter, incoming.StartChapter)
	if trimmed := strings.TrimSpace(incoming.Type); trimmed != "" {
		merged.Type = trimmed
	}
	// A resolved hook stays resolved: a later mention cannot un-pay a promise.
	if existing.Status != HookStatusResolved {
		merged.Status = incoming.Status
	}
	merged.LastAdvancedChapter = maxInt(existing.LastAdvancedChapter, incoming.LastAdvancedChapter)
	if trimmed := strings.TrimSpace(incoming.ExpectedPayoff); trimmed != "" {
		merged.ExpectedPayoff = trimmed
	}
	if trimmed := strings.TrimSpace(incoming.Notes); trimmed != "" {
		merged.Notes = trimmed
	}
	return merged, nil
}

// applyFactOps folds the fact operations into the current state.
//
// The subtlety is what an upsert means: adding "Alice / trust / Bob" at chapter 7
// must not leave "Alice / trust / Carol" looking current, so every OTHER active
// value of the same subject+predicate is expired first. That is what makes the
// pool describe one coherent present rather than an accumulating log.
func applyFactOps(currentState CurrentStateState, delta RuntimeStateDelta) CurrentStateState {
	facts := make([]CurrentStateFact, 0, len(currentState.Facts)+len(delta.FactOps.Upsert))
	facts = append(facts, currentState.Facts...)

	for _, selector := range delta.FactOps.Expire {
		subject := strings.TrimSpace(selector.Subject)
		predicate := strings.TrimSpace(selector.Predicate)
		var object *string
		if selector.Object != nil {
			trimmed := strings.TrimSpace(*selector.Object)
			object = &trimmed
		}

		for index := range facts {
			if !facts[index].ActiveAt(delta.Chapter) {
				continue
			}
			if !factMatches(facts[index], subject, predicate, object) {
				continue
			}
			expired := maxInt(0, delta.Chapter-1)
			facts[index].ValidUntilChapter = &expired
		}
	}

	for _, input := range delta.FactOps.Upsert {
		subject := strings.TrimSpace(input.Subject)
		predicate := strings.TrimSpace(input.Predicate)
		object := strings.TrimSpace(input.Object)

		alreadyCurrent := false
		for _, fact := range facts {
			if fact.ActiveAt(delta.Chapter) && factMatches(fact, subject, predicate, &object) {
				alreadyCurrent = true
				break
			}
		}
		if alreadyCurrent {
			continue
		}

		for index := range facts {
			if !facts[index].ActiveAt(delta.Chapter) {
				continue
			}
			if facts[index].Subject != subject || facts[index].Predicate != predicate {
				continue
			}
			expired := maxInt(0, delta.Chapter-1)
			facts[index].ValidUntilChapter = &expired
		}

		facts = append(facts, CurrentStateFact{
			Subject:           subject,
			Predicate:         predicate,
			Object:            object,
			ValidFromChapter:  delta.Chapter,
			ValidUntilChapter: nil,
			SourceChapter:     delta.Chapter,
		})
	}

	sortFacts(facts)

	return CurrentStateState{Chapter: delta.Chapter, Facts: facts}
}

// applySummaryDelta inserts the chapter's summary row.
func applySummaryDelta(state ChapterSummariesState, delta RuntimeStateDelta, allowReapply bool) ChapterSummariesState {
	if delta.ChapterSummary == nil {
		rows := make([]ChapterSummaryRow, len(state.Rows))
		copy(rows, state.Rows)
		sortSummaries(rows)
		return ChapterSummariesState{Rows: rows}
	}

	rows := make([]ChapterSummaryRow, 0, len(state.Rows)+1)
	for _, row := range state.Rows {
		if allowReapply && row.Chapter == delta.ChapterSummary.Chapter {
			continue
		}
		rows = append(rows, row)
	}
	rows = append(rows, *delta.ChapterSummary)
	sortSummaries(rows)

	return ChapterSummariesState{Rows: rows}
}

// factMatches reports whether a fact has the selected key.
func factMatches(fact CurrentStateFact, subject, predicate string, object *string) bool {
	if fact.Subject != subject || fact.Predicate != predicate {
		return false
	}
	return object == nil || fact.Object == *object
}

// cloneHook copies a hook, including its slices, so a merge cannot mutate the
// caller's snapshot through a shared backing array.
func cloneHook(hook HookRecord) HookRecord {
	cloned := hook
	if hook.DependsOn != nil {
		cloned.DependsOn = make([]string, len(hook.DependsOn))
		copy(cloned.DependsOn, hook.DependsOn)
	}
	return cloned
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
