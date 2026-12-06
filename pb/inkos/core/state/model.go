// Package state is the authoritative runtime state of an InkOS book, ported from
// `packages/core/src/models/runtime-state.ts` and
// `packages/core/src/state/*.ts`.
//
// # The truth rule, stated once
//
// The JSON files under `story/state/` are the ONLY authoritative source of book
// truth:
//
//	story/state/manifest.json           Manifest
//	story/state/current_state.json      CurrentStateState
//	story/state/hooks.json              HooksState
//	story/state/chapter_summaries.json  ChapterSummariesState
//
// The Markdown files beside them (`story/current_state.md`,
// `story/pending_hooks.md`, `story/chapter_summaries.md`) are PROJECTIONS rendered
// from that JSON. They are never read back as truth, and nothing in this package
// ever parses them: the store writes them, and only Load reads the JSON. A
// projection that disagrees with the JSON is a stale projection, not a second
// opinion — rebuild it from the JSON.
//
// # Parity with upstream
//
// The structs mirror upstream's Zod schemas field for field, including the
// camelCase JSON names, so a book directory written by InkOS loads here and one
// written here loads in InkOS. The constraints are Zod's (`min(1)`, `int()`,
// `enum`, `.strict()`), and `.strict()` in particular means an UNKNOWN FIELD IS AN
// ERROR — see DecodeStrict.
package state

// SchemaVersion is the only manifest schema version this port understands.
//
// Upstream pins it with `z.literal(2)`: a book carrying another version is
// refused rather than guessed at.
const SchemaVersion = 2

// Language is the book's prose language, which selects the projection headers.
type Language string

// The two languages upstream supports.
const (
	LanguageZH Language = "zh"
	LanguageEN Language = "en"
)

// Valid reports whether the value is one upstream's enum accepts.
func (l Language) Valid() bool {
	return l == LanguageZH || l == LanguageEN
}

// HookStatus is a hook's lifecycle state.
type HookStatus string

// The five hook statuses.
const (
	HookStatusOpen        HookStatus = "open"
	HookStatusProgressing HookStatus = "progressing"
	HookStatusDeferred    HookStatus = "deferred"
	HookStatusResolved    HookStatus = "resolved"
	HookStatusSuperseded  HookStatus = "superseded"
)

// Valid reports whether the value is one upstream's enum accepts.
func (s HookStatus) Valid() bool {
	switch s {
	case HookStatusOpen, HookStatusProgressing, HookStatusDeferred,
		HookStatusResolved, HookStatusSuperseded:
		return true
	}
	return false
}

// Manifest is `story/state/manifest.json`.
type Manifest struct {
	SchemaVersion      int      `json:"schemaVersion"`
	Language           Language `json:"language"`
	LastAppliedChapter int      `json:"lastAppliedChapter"`
	ProjectionVersion  int      `json:"projectionVersion"`
}

// HookRecord is one pending-promise row: something the story has set up and not
// yet paid off.
//
// ExpectedPayoff is a plain string, not min(1): an EXISTING hook may carry an
// empty payoff (upstream's comment says so), while a NEW candidate must supply
// one — see NewHookCandidate.
type HookRecord struct {
	HookID              string     `json:"hookId"`
	StartChapter        int        `json:"startChapter"`
	Type                string     `json:"type"`
	Status              HookStatus `json:"status"`
	LastAdvancedChapter int        `json:"lastAdvancedChapter"`
	ExpectedPayoff      string     `json:"expectedPayoff"`
	Notes               string     `json:"notes"`
	DependsOn           []string   `json:"dependsOn,omitempty"`
	PaysOffInArc        string     `json:"paysOffInArc,omitempty"`
}

// HooksState is `story/state/hooks.json`.
type HooksState struct {
	Hooks []HookRecord `json:"hooks"`
}

// ChapterSummaryRow is one row of `story/state/chapter_summaries.json`.
type ChapterSummaryRow struct {
	Chapter      int    `json:"chapter"`
	Title        string `json:"title"`
	Characters   string `json:"characters"`
	Events       string `json:"events"`
	StateChanges string `json:"stateChanges"`
	HookActivity string `json:"hookActivity"`
	Mood         string `json:"mood"`
	ChapterType  string `json:"chapterType"`
}

// ChapterSummariesState is `story/state/chapter_summaries.json`.
type ChapterSummariesState struct {
	Rows []ChapterSummaryRow `json:"rows"`
}

// CurrentStateFact is one active fact about the world.
//
// A fact is true while ValidUntilChapter is nil or >= the state's chapter. The
// reducer expires a fact by setting ValidUntilChapter to the chapter BEFORE the
// one being applied, so "expired at 7" means "still true in 6" — that off-by-one
// is upstream's, and the projection and the reducer share One predicate so they
// cannot disagree about it.
type CurrentStateFact struct {
	Subject           string `json:"subject"`
	Predicate         string `json:"predicate"`
	Object            string `json:"object"`
	ValidFromChapter  int    `json:"validFromChapter"`
	ValidUntilChapter *int   `json:"validUntilChapter"`
	SourceChapter     int    `json:"sourceChapter"`
}

// ActiveAt reports whether the fact is true in the given chapter.
func (f CurrentStateFact) ActiveAt(chapter int) bool {
	return f.ValidUntilChapter == nil || *f.ValidUntilChapter >= chapter
}

// CurrentStateState is `story/state/current_state.json`.
type CurrentStateState struct {
	Chapter int                `json:"chapter"`
	Facts   []CurrentStateFact `json:"facts"`
}

// StateFactInput is a fact the reducer should add.
type StateFactInput struct {
	Subject   string `json:"subject"`
	Predicate string `json:"predicate"`
	Object    string `json:"object"`
}

// StateFactSelector names facts to expire. A nil Object selects every object of
// that subject+predicate.
type StateFactSelector struct {
	Subject   string  `json:"subject"`
	Predicate string  `json:"predicate"`
	Object    *string `json:"object,omitempty"`
}

// StateFactOps are the fact changes a delta proposes.
type StateFactOps struct {
	Upsert []StateFactInput    `json:"upsert"`
	Expire []StateFactSelector `json:"expire"`
}

// HookOps are the hook changes a delta proposes.
//
// Mention is carried but not applied by the reducer: the arbiter consumes it and
// an auditor reads it. It stays in the shape because a delta saved by upstream
// carries it, and dropping it would make the two sides' files differ.
type HookOps struct {
	Upsert  []HookRecord `json:"upsert"`
	Mention []string     `json:"mention"`
	Resolve []string     `json:"resolve"`
	Defer   []string     `json:"defer"`
}

// NewHookCandidate is a hook the settler SUGGESTS. It is not a hook yet: the
// arbiter decides whether a candidate becomes a record, so a model cannot mint
// hooks by asserting them.
type NewHookCandidate struct {
	Type           string `json:"type"`
	ExpectedPayoff string `json:"expectedPayoff"`
	Notes          string `json:"notes"`
}

// RuntimeStateDelta is the ONLY shape through which the pipeline may change
// authoritative state.
//
// This is the patch-only rule expressed as a type: a stage returns a delta, the
// core validates it and applies it atomically. No agent writes
// current_state.json, and there is no code path here that would let one.
type RuntimeStateDelta struct {
	Chapter           int                `json:"chapter"`
	FactOps           StateFactOps       `json:"factOps"`
	HookOps           HookOps            `json:"hookOps"`
	NewHookCandidates []NewHookCandidate `json:"newHookCandidates"`
	ChapterSummary    *ChapterSummaryRow `json:"chapterSummary,omitempty"`
}

// Snapshot is the four authoritative files as one value: what Load returns and
// what Save writes.
type Snapshot struct {
	Manifest         Manifest
	CurrentState     CurrentStateState
	Hooks            HooksState
	ChapterSummaries ChapterSummariesState
}
