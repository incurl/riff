package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	pkgerrors "github.com/pkg/errors"
)

// The issue codes upstream's validator reports.
//
// They are part of the contract, not a convenience: the store formats them into
// the error a caller sees and the pipeline's recovery paths read them. The CODES
// are reproduced exactly; the MESSAGES are not, because upstream's are Zod's
// generated prose and nothing parses them.
const (
	IssueInvalidManifest             = "invalid_manifest"
	IssueInvalidCurrentState         = "invalid_current_state"
	IssueInvalidHooksState           = "invalid_hooks_state"
	IssueInvalidChapterSummaries     = "invalid_chapter_summaries_state"
	IssueDuplicateHookID             = "duplicate_hook_id"
	IssueDuplicateSummaryChapter     = "duplicate_summary_chapter"
	IssueCurrentStateAheadOfManifest = "current_state_ahead_of_manifest"
	IssueValidatorCrash              = "validator_crash"
)

// Issue is one validation problem.
type Issue struct {
	Code    string
	Message string
	Path    string
}

// String renders the issue the way a load failure is formatted.
func (i Issue) String() string {
	if i.Path == "" {
		return i.Code
	}
	return i.Code + "@" + i.Path
}

// Validate reports every problem in a snapshot.
//
// The shape mirrors upstream's `validateRuntimeState`: one issue per failing
// schema (not one per field), then the cross-file invariants. A snapshot with no
// issues is safe to save.
func Validate(s Snapshot) []Issue {
	issues := make([]Issue, 0, 4)

	if errs := validateManifest(s.Manifest); len(errs) > 0 {
		issues = append(issues, Issue{IssueInvalidManifest, strings.Join(errs, "; "), "manifest"})
	}
	if errs := validateCurrentState(s.CurrentState); len(errs) > 0 {
		issues = append(issues, Issue{IssueInvalidCurrentState, strings.Join(errs, "; "), "currentState"})
	}
	if errs := validateHooks(s.Hooks); len(errs) > 0 {
		issues = append(issues, Issue{IssueInvalidHooksState, strings.Join(errs, "; "), "hooks"})
	}
	if errs := validateChapterSummaries(s.ChapterSummaries); len(errs) > 0 {
		issues = append(issues, Issue{IssueInvalidChapterSummaries, strings.Join(errs, "; "), "chapterSummaries"})
	}

	seenHooks := make(map[string]struct{}, len(s.Hooks.Hooks))
	for _, hook := range s.Hooks.Hooks {
		if _, dup := seenHooks[hook.HookID]; dup {
			issues = append(issues, Issue{
				IssueDuplicateHookID,
				"duplicate hook id: " + hook.HookID,
				"hooks." + hook.HookID,
			})
		}
		seenHooks[hook.HookID] = struct{}{}
	}

	seenChapters := make(map[int]struct{}, len(s.ChapterSummaries.Rows))
	for _, row := range s.ChapterSummaries.Rows {
		if _, dup := seenChapters[row.Chapter]; dup {
			issues = append(issues, Issue{
				IssueDuplicateSummaryChapter,
				fmt.Sprintf("duplicate summary chapter: %d", row.Chapter),
				fmt.Sprintf("chapterSummaries.%d", row.Chapter),
			})
		}
		seenChapters[row.Chapter] = struct{}{}
	}

	if s.CurrentState.Chapter > s.Manifest.LastAppliedChapter {
		issues = append(issues, Issue{
			IssueCurrentStateAheadOfManifest,
			fmt.Sprintf("current state chapter %d exceeds manifest %d",
				s.CurrentState.Chapter, s.Manifest.LastAppliedChapter),
			"currentState.chapter",
		})
	}

	return issues
}

// validateManifest mirrors StateManifestSchema.
func validateManifest(m Manifest) []string {
	var errs []string
	if m.SchemaVersion != SchemaVersion {
		errs = append(errs, fmt.Sprintf("schemaVersion must be %d, got %d", SchemaVersion, m.SchemaVersion))
	}
	if !m.Language.Valid() {
		errs = append(errs, fmt.Sprintf("language must be zh or en, got %q", m.Language))
	}
	if m.LastAppliedChapter < 0 {
		errs = append(errs, "lastAppliedChapter must be >= 0")
	}
	if m.ProjectionVersion < 1 {
		errs = append(errs, "projectionVersion must be >= 1")
	}
	return errs
}

// validateHooks mirrors HooksStateSchema.
func validateHooks(h HooksState) []string {
	var errs []string
	for index, hook := range h.Hooks {
		where := fmt.Sprintf("hooks[%d]", index)

		if hook.HookID == "" {
			errs = append(errs, where+".hookId must not be empty")
		}
		if hook.StartChapter < 0 {
			errs = append(errs, where+".startChapter must be >= 0")
		}
		if hook.Type == "" {
			errs = append(errs, where+".type must not be empty")
		}
		if !hook.Status.Valid() {
			errs = append(errs, fmt.Sprintf("%s.status is not a hook status: %q", where, hook.Status))
		}
		if hook.LastAdvancedChapter < 0 {
			errs = append(errs, where+".lastAdvancedChapter must be >= 0")
		}
		for depIndex, dep := range hook.DependsOn {
			if dep == "" {
				errs = append(errs, fmt.Sprintf("%s.dependsOn[%d] must not be empty", where, depIndex))
			}
		}
	}
	return errs
}

// validateCurrentState mirrors CurrentStateStateSchema.
func validateCurrentState(c CurrentStateState) []string {
	var errs []string
	if c.Chapter < 0 {
		errs = append(errs, "chapter must be >= 0")
	}
	for index, fact := range c.Facts {
		where := fmt.Sprintf("facts[%d]", index)

		if fact.Subject == "" {
			errs = append(errs, where+".subject must not be empty")
		}
		if fact.Predicate == "" {
			errs = append(errs, where+".predicate must not be empty")
		}
		if fact.Object == "" {
			errs = append(errs, where+".object must not be empty")
		}
		if fact.ValidFromChapter < 0 {
			errs = append(errs, where+".validFromChapter must be >= 0")
		}
		if fact.ValidUntilChapter != nil && *fact.ValidUntilChapter < 0 {
			errs = append(errs, where+".validUntilChapter must be >= 0 when set")
		}
		if fact.SourceChapter < 0 {
			errs = append(errs, where+".sourceChapter must be >= 0")
		}
	}
	return errs
}

// validateChapterSummaries mirrors ChapterSummariesStateSchema.
func validateChapterSummaries(c ChapterSummariesState) []string {
	var errs []string
	for index, row := range c.Rows {
		where := fmt.Sprintf("rows[%d]", index)

		if row.Chapter < 1 {
			errs = append(errs, where+".chapter must be >= 1")
		}
		if row.Title == "" {
			errs = append(errs, where+".title must not be empty")
		}
	}
	return errs
}

// ValidateDelta mirrors RuntimeStateDeltaSchema.
//
// It is separate from Validate because a delta is validated BEFORE anything is
// applied: a malformed patch must never reach the reducer, or a half-validated
// patch could move state.
func ValidateDelta(d RuntimeStateDelta) []string {
	var errs []string

	if d.Chapter < 1 {
		errs = append(errs, "chapter must be >= 1")
	}
	for index, fact := range d.FactOps.Upsert {
		where := fmt.Sprintf("factOps.upsert[%d]", index)
		if fact.Subject == "" {
			errs = append(errs, where+".subject must not be empty")
		}
		if fact.Predicate == "" {
			errs = append(errs, where+".predicate must not be empty")
		}
		if fact.Object == "" {
			errs = append(errs, where+".object must not be empty")
		}
	}
	for index, selector := range d.FactOps.Expire {
		where := fmt.Sprintf("factOps.expire[%d]", index)
		if selector.Subject == "" {
			errs = append(errs, where+".subject must not be empty")
		}
		if selector.Predicate == "" {
			errs = append(errs, where+".predicate must not be empty")
		}
		if selector.Object != nil && *selector.Object == "" {
			errs = append(errs, where+".object must not be empty when present")
		}
	}
	for index, hook := range d.HookOps.Upsert {
		where := fmt.Sprintf("hookOps.upsert[%d]", index)
		if hook.HookID == "" {
			errs = append(errs, where+".hookId must not be empty")
		}
		if hook.StartChapter < 0 {
			errs = append(errs, where+".startChapter must be >= 0")
		}
		if hook.Type == "" {
			errs = append(errs, where+".type must not be empty")
		}
		if !hook.Status.Valid() {
			errs = append(errs, fmt.Sprintf("%s.status is not a hook status: %q", where, hook.Status))
		}
		if hook.LastAdvancedChapter < 0 {
			errs = append(errs, where+".lastAdvancedChapter must be >= 0")
		}
	}
	for index, value := range d.HookOps.Mention {
		if value == "" {
			errs = append(errs, fmt.Sprintf("hookOps.mention[%d] must not be empty", index))
		}
	}
	for index, value := range d.HookOps.Resolve {
		if value == "" {
			errs = append(errs, fmt.Sprintf("hookOps.resolve[%d] must not be empty", index))
		}
	}
	for index, value := range d.HookOps.Defer {
		if value == "" {
			errs = append(errs, fmt.Sprintf("hookOps.defer[%d] must not be empty", index))
		}
	}
	for index, candidate := range d.NewHookCandidates {
		where := fmt.Sprintf("newHookCandidates[%d]", index)
		if candidate.Type == "" {
			errs = append(errs, where+".type must not be empty")
		}
		if candidate.ExpectedPayoff == "" {
			// A CANDIDATE needs a payoff. An existing hook may not — see HookRecord.
			errs = append(errs, where+".expectedPayoff must not be empty")
		}
	}
	if d.ChapterSummary != nil {
		if d.ChapterSummary.Chapter < 1 {
			errs = append(errs, "chapterSummary.chapter must be >= 1")
		}
		if d.ChapterSummary.Title == "" {
			errs = append(errs, "chapterSummary.title must not be empty")
		}
	}

	return errs
}

// DecodeStrict unmarshals JSON the way a Zod `.strict()` schema does: an unknown
// field is an ERROR, not something to ignore.
//
// That is the "reject malformed state payloads early" requirement, and it is also
// parity: upstream's schemas are strict, so a hand-edited truth file with a
// misspelled key fails to load in InkOS. Ignoring the key here would make this
// port accept a file InkOS refuses — and then drop the value on the next save,
// quietly deleting what the author wrote.
func DecodeStrict(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(dst); err != nil {
		return pkgerrors.Wrap(err, "inkos/state: malformed JSON")
	}
	if decoder.More() {
		return pkgerrors.Errorf("inkos/state: trailing data after the JSON value")
	}
	return nil
}
