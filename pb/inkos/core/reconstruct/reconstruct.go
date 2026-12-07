// Package reconstruct turns an existing manuscript into a book with state.
//
// # IT IS A RECONSTRUCTION, NOT AN IMPORT
//
// Importing a manuscript is the easy half: copy the files, and the text is
// there. The hard half is that a book with prose and no state is a book nobody
// can continue — the pipeline writes chapter N+1 against the truth files, and
// with no truth files there is nothing to write against.
//
// So the manuscript is READ, and its facts, hooks and chapter summaries are
// RECONSTRUCTED into the same state deltas the pipeline's settler produces.
// The reducer is the same one, the files are the same ones, and the book that
// comes out is a book the pipeline can continue.
//
// # EVERY CLAIM CITES ITS EVIDENCE
//
// The reconstruction is a set of claims about a text, and a claim about a text
// is either supported by the text or it is invention. So every claim carries
// the exact quotes it rests on, and a quote that does not appear VERBATIM in
// the cited chapter is refused.
//
// This is upstream's rule and it is the whole difference between a
// reconstruction and a fabrication. A model asked to reconstruct a manuscript
// will happily produce a character who "seems to prefer winter" — and without
// the citation check that sentence lands in the truth files as canon.
//
// # CONTRADICTIONS ARE MARKED, NOT RESOLVED
//
// A manuscript that says two different things about the same fact keeps BOTH
// readings and carries a conflict marker. Silently choosing one is how a
// reconstruction becomes a lie: the reader cannot tell which half the book
// believes.
//
// # THE IMPORTER NEVER REWRITES
//
// The imported prose is authoritative. A reconstruction reads the text and
// writes the STATE; it never edits the prose, and it never invents canon to
// make the project look complete.
package reconstruct

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/state"
)

// The reconstruction's outputs.
//
// A reconstruction answers seven questions, and the rubric says so: chapter
// order and titles; character identity, voice, goals, relationships and last
// known state; world rules and exceptions; timeline and location changes;
// revealed facts versus reader-facing uncertainty; planted, advanced, resolved
// and dormant hooks; current conflict, unresolved costs and immediate
// continuation pressure.
//
// The Deltas carry the first six into the reducer. The report carries the last
// one to the operator, because a continuation point is a question for the
// author, not a fact the book can hold.

// Chapter is one imported chapter.
type Chapter struct {
	// Number is the chapter's number.
	Number int
	// Title is the chapter's title.
	Title string
	// Text is the chapter's prose.
	Text string
}

// Claim is one statement about the manuscript, with its evidence.
//
// It is the unit of the reconstruction: a fact, a hook, a summary — each is a
// claim, and each cites the text it rests on.
type Claim struct {
	// Kind is what the claim is about: "fact", "hook", "summary", "conflict".
	Kind string
	// Text is the claim.
	Text string
	// Subject and Predicate and Object carry a claim that is a fact, so it can be
	// turned into a state fact without re-parsing prose.
	Subject   string `json:"subject,omitempty"`
	Predicate string `json:"predicate,omitempty"`
	Object    string `json:"object,omitempty"`
	// HookType and Payoff carry a claim that is a hook.
	HookType string `json:"hookType,omitempty"`
	Payoff   string `json:"payoff,omitempty"`
	// Chapter is the chapter the claim is about.
	Chapter int `json:"chapter,omitempty"`
	// Evidence is the exact quotes from the text that support the claim.
	//
	// A quote that does not appear VERBATIM in the chapter is refused, so a
	// claim that cites nothing cannot survive.
	Evidence []string `json:"evidence"`
}

// Conflict is a contradiction the manuscript carries.
//
// Both readings are kept, because silently choosing one is how a
// reconstruction becomes a lie.
type Conflict struct {
	// Subject and Predicate name the fact the two readings disagree about.
	Subject   string `json:"subject"`
	Predicate string `json:"predicate"`
	// Readings are the competing accounts.
	Readings []Reading `json:"readings"`
	// Chapter is where the later reading appears.
	Chapter int `json:"chapter"`
}

// Reading is one account of a fact.
type Reading struct {
	// Object is what the account says.
	Object string `json:"object"`
	// Chapter is where the account appears.
	Chapter int `json:"chapter"`
	// Evidence is the quote that carries it.
	Evidence []string `json:"evidence"`
}

// Report is what the reconstruction produced.
//
// It is the operator's summary: what was reconstructed, what was left
// uncertain, and where the book may safely continue.
type Report struct {
	// Chapters is how many chapters were reconstructed.
	Chapters int `json:"chapters"`
	// Facts is how many facts were reconstructed.
	Facts int `json:"facts"`
	// Hooks is how many hooks were reconstructed.
	Hooks int `json:"hooks"`
	// Conflicts is how many contradictions were found.
	Conflicts int `json:"conflicts"`
	// Uncertainties are the claims the text does not settle.
	//
	// They are reported rather than dropped: a gap the text leaves is a fact
	// about the text, and hiding it is how an author finds out three chapters
	// later that the book decided something on their behalf.
	Uncertainties []string `json:"uncertainties,omitempty"`
	// ContinuationPoint is where the book may safely continue.
	ContinuationPoint int `json:"continuationPoint"`
}

// Result is the reconstruction's output.
type Result struct {
	// Report is the summary.
	Report Report
	// Deltas are the state deltas, one per chapter, in chapter order.
	//
	// They are the SAME shape the pipeline's settler produces, so the reducer
	// that applies a written chapter's state applies a reconstructed one
	// unchanged.
	Deltas []*state.RuntimeStateDelta
	// Conflicts are the contradictions the manuscript carries.
	Conflicts []Conflict
}

// ModelPort is the seam between the reconstruction and the model.
//
// # WHY IT IS AN INTERFACE
//
// The reconstruction's own logic — validating evidence, folding claims into
// deltas, spotting contradictions — is pure and must be testable without a
// model. The model is the part that READS the text and proposes claims.
//
// A seam that is an interface is what makes the reconstruction testable at
// all: the evidence rules are the rules that keep a reconstruction from
// becoming a fabrication, and they cannot be tested against a model that
// invents a quote.
type ModelPort interface {
	// Reconstruct proposes the claims a chapter supports.
	//
	// The claims are a PROPOSAL: the reconstruction validates every one of them
	// against the text before it becomes part of the book.
	Reconstruct(ctx context.Context, request ReconstructRequest) ([]Claim, error)
}

// ReconstructRequest asks a model what a chapter supports.
type ReconstructRequest struct {
	// Chapter is the chapter's number.
	Chapter int
	// Title is the chapter's title.
	Title string
	// Text is the chapter's prose.
	Text string
	// KnownFacts are the facts reconstructed so far, so the model does not
	// re-propose them.
	KnownFacts []state.CurrentStateFact
	// KnownHooks are the hooks reconstructed so far.
	KnownHooks []state.HookRecord
}

// Reconstruct reads a manuscript and produces the state that describes it.
//
// # THE ORDER IS THE CHAPTER ORDER
//
// The chapters are reconstructed in order, because a chapter's claims depend on
// the chapters before it: a fact that chapter nine contradicts is a conflict
// only if chapter one established it.
//
// # EVERY CLAIM IS CHECKED AGAINST THE TEXT
//
// A claim whose evidence does not appear VERBATIM in the chapter is DROPPED,
// and the drop is reported. A claim with no evidence at all is dropped too:
// a claim that cites nothing supports nothing.
func Reconstruct(ctx context.Context, model ModelPort, chapters []Chapter) (Result, error) {
	if model == nil {
		return Result{}, ErrNoModel
	}

	if len(chapters) == 0 {
		return Result{}, ErrNoChapters
	}

	result := Result{}

	knownFacts := make([]state.CurrentStateFact, 0)
	knownHooks := make([]state.HookRecord, 0)

	for _, chapter := range chapters {
		claims, err := model.Reconstruct(ctx, ReconstructRequest{
			Chapter:    chapter.Number,
			Title:      chapter.Title,
			Text:       chapter.Text,
			KnownFacts: knownFacts,
			KnownHooks: knownHooks,
		})
		if err != nil {
			return result, pkgerrors.Wrapf(err, "inkos/reconstruct: chapter %d", chapter.Number)
		}

		// The evidence check. A claim the text does not support is dropped, and
		// the drop is REPORTED — a reconstruction that silently discards claims
		// looks complete while having lost them.
		supported := make([]Claim, 0, len(claims))
		for _, claim := range claims {
			if len(claim.Evidence) == 0 {
				result.Report.Uncertainties = append(result.Report.Uncertainties,
					fmt.Sprintf("chapter %d: %s (no evidence)", chapter.Number, claim.Text))
				continue
			}

			if !EvidenceIsVerbatim(chapter.Text, claim.Evidence) {
				result.Report.Uncertainties = append(result.Report.Uncertainties,
					fmt.Sprintf("chapter %d: %s (evidence not found in the text)", chapter.Number, claim.Text))
				continue
			}

			supported = append(supported, claim)
		}

		delta := &state.RuntimeStateDelta{
			Chapter: chapter.Number,
			FactOps: state.StateFactOps{},
			HookOps: state.HookOps{},
		}

		for _, claim := range supported {
			switch claim.Kind {
			case "fact":
				if claim.Subject == "" || claim.Predicate == "" || claim.Object == "" {
					continue
				}

				delta.FactOps.Upsert = append(delta.FactOps.Upsert, state.StateFactInput{
					Subject:   claim.Subject,
					Predicate: claim.Predicate,
					Object:    claim.Object,
				})

				knownFacts = append(knownFacts, state.CurrentStateFact{
					Subject:          claim.Subject,
					Predicate:        claim.Predicate,
					Object:           claim.Object,
					ValidFromChapter: chapter.Number,
					SourceChapter:    chapter.Number,
				})

			case "hook":
				if claim.HookType == "" {
					continue
				}

				hook := state.HookRecord{
					HookID:       fmt.Sprintf("imported-%d-%d", chapter.Number, len(delta.HookOps.Upsert)+1),
					StartChapter: chapter.Number,
					Type:         claim.HookType,
					// An imported hook is OPEN: it was planted in the manuscript and
					// nothing has resolved it yet. Upstream's vocabulary has no
					// "planted", and inventing one would make the file unreadable
					// by the reducer.
					Status:         state.HookStatusOpen,
					ExpectedPayoff: claim.Payoff,
					Notes:          claim.Text,
				}

				delta.HookOps.Upsert = append(delta.HookOps.Upsert, hook)
				knownHooks = append(knownHooks, hook)

			case "summary":
				if claim.Text == "" {
					continue
				}

				summary := state.ChapterSummaryRow{
					Chapter: chapter.Number,
					Title:   chapter.Title,
					Events:  claim.Text,
				}
				delta.ChapterSummary = &summary

			default:
				// A claim of a kind the reconstruction does not know is DROPPED,
				// not guessed at. A model cannot introduce a new kind of claim
				// and have it land in the truth files.
			}
		}

		result.Deltas = append(result.Deltas, delta)
	}

	// The conflicts, once every chapter has been read.
	result.Conflicts = findConflicts(knownFacts)
	result.Report.Conflicts = len(result.Conflicts)
	result.Report.Facts = len(knownFacts)
	result.Report.Hooks = len(knownHooks)
	result.Report.Chapters = len(chapters)

	// The continuation point: the chapter after the last one reconstructed.
	result.Report.ContinuationPoint = len(chapters) + 1

	return result, nil
}

// EvidenceIsVerbatim reports whether every quote appears in the text.
//
// The quotes are matched VERBATIM: a paraphrase is not evidence, because a
// paraphrase is the model writing prose rather than the text speaking.
//
// The match is on the whitespace-normalised text, because a quote that
// reproduced the text's line breaks but not its indentation is still the same
// words.
func EvidenceIsVerbatim(text string, quotes []string) bool {
	if len(quotes) == 0 {
		return false
	}

	normalised := NormalizeEvidenceText(text)

	for _, quote := range quotes {
		if strings.TrimSpace(quote) == "" {
			return false
		}

		if !strings.Contains(normalised, NormalizeEvidenceText(quote)) {
			return false
		}
	}

	return true
}

// NormalizeEvidenceText puts a text into the form the evidence match uses.
//
// The line endings are unified and the runs of whitespace collapse, so a quote
// that reproduced the text's wrapping but not its spacing still matches. The
// WORDS are what must match; the layout is not evidence.
func NormalizeEvidenceText(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")

	return strings.Join(strings.Fields(value), " ")
}

// findConflicts spots the facts the manuscript contradicts.
//
// A conflict is a subject and predicate the text says two different things
// about. Both readings are kept.
func findConflicts(facts []state.CurrentStateFact) []Conflict {
	byKey := make(map[string][]state.CurrentStateFact)

	for _, fact := range facts {
		key := fact.Subject + "\x00" + fact.Predicate
		byKey[key] = append(byKey[key], fact)
	}

	conflicts := make([]Conflict, 0)

	for _, group := range byKey {
		objects := make(map[string]bool)
		for _, fact := range group {
			objects[fact.Object] = true
		}

		if len(objects) < 2 {
			continue
		}

		conflict := Conflict{
			Subject:   group[0].Subject,
			Predicate: group[0].Predicate,
		}

		for _, fact := range group {
			conflict.Readings = append(conflict.Readings, Reading{
				Object:  fact.Object,
				Chapter: fact.SourceChapter,
			})
			if fact.SourceChapter > conflict.Chapter {
				conflict.Chapter = fact.SourceChapter
			}
		}

		conflicts = append(conflicts, conflict)
	}

	return conflicts
}

// The refusals a reconstruction can make.
var (
	// ErrNoModel means the reconstruction had no model to call.
	ErrNoModel = pkgerrors.New("inkos/reconstruct: no model was configured")
	// ErrNoChapters means the manuscript was empty.
	ErrNoChapters = pkgerrors.New("inkos/reconstruct: the manuscript has no chapters")
)

// DecodeClaims decodes the model's answer.
//
// A malformed answer is an ERROR, not an empty result: a reconstruction that
// treated it as "nothing found" would report a book it had not read.
func DecodeClaims(answer string) ([]Claim, error) {
	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return nil, pkgerrors.New("inkos/reconstruct: the model returned nothing")
	}

	var claims []Claim
	if err := json.Unmarshal([]byte(StripCodeFences(trimmed)), &claims); err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/reconstruct: the model's answer was not valid JSON")
	}

	return claims, nil
}

// StripCodeFences removes a Markdown code fence around a JSON answer.
func StripCodeFences(value string) string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}

	trimmed = strings.TrimPrefix(trimmed, "```")

	// The opening fence may name a language.
	if index := strings.IndexByte(trimmed, '\n'); index >= 0 {
		first := strings.TrimSpace(trimmed[:index])
		if first == "" || !strings.ContainsAny(first, "{[") {
			trimmed = trimmed[index+1:]
		}
	}

	trimmed = strings.TrimSuffix(strings.TrimSpace(trimmed), "```")

	return strings.TrimSpace(trimmed)
}
