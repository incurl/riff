package reconstruct

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/incurl/riff/pb/inkos/core/state"
)

// fakeModel is a ModelPort that answers from a script.
//
// It exists because the reconstruction's own logic — the evidence rules, the
// folding into deltas, the conflict detection — is the part that must not be
// wrong, and it must be testable against a model that lies.
type fakeModel struct {
	// claims is the answer, keyed by chapter.
	claims map[int][]Claim
	// err is returned when set.
	err error
	// calls counts the reconstruct calls.
	calls int
}

func (f *fakeModel) Reconstruct(_ context.Context, request ReconstructRequest) ([]Claim, error) {
	f.calls++

	if f.err != nil {
		return nil, f.err
	}

	return f.claims[request.Chapter], nil
}

// sampleChapters returns a two-chapter manuscript.
func sampleChapters() []Chapter {
	return []Chapter{
		{
			Number: 1,
			Title:  "The Arrival",
			Text:   "# The Arrival\n\nMarin arrived at the harbour before dawn.\n\nShe carried a brass key.\n",
		},
		{
			Number: 2,
			Title:  "The Key",
			Text:   "# The Key\n\nThe key was made of bone, not brass.\n\nMarin said nothing about it.\n",
		},
	}
}

// TestReconstruct_EveryClaimMustCiteTheText pins the evidence rule.
//
// A claim whose quote does not appear VERBATIM in the chapter is dropped. This
// is the whole difference between a reconstruction and a fabrication: a model
// asked to reconstruct a manuscript will happily produce a character who
// "seems to prefer winter", and without this rule that sentence lands in the
// truth files as canon.
func TestReconstruct_EveryClaimMustCiteTheText(t *testing.T) {
	chapters := sampleChapters()

	model := &fakeModel{claims: map[int][]Claim{
		1: {
			{
				Kind:      "fact",
				Subject:   "Marin",
				Predicate: "arrived at",
				Object:    "the harbour",
				Evidence:  []string{"Marin arrived at the harbour before dawn."},
			},
			{
				// The key is brass in chapter one — but this quote is not in
				// the text, so the claim is dropped.
				Kind:      "fact",
				Subject:   "Marin",
				Predicate: "carried",
				Object:    "a silver key",
				Evidence:  []string{"Marin carried a silver key."},
			},
		},
	}}

	result, err := Reconstruct(context.Background(), model, chapters)
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if len(result.Deltas) != 2 {
		t.Fatalf("got %d deltas, want 2", len(result.Deltas))
	}

	// The supported claim survived.
	if len(result.Deltas[0].FactOps.Upsert) != 1 {
		t.Fatalf("chapter one has %d facts, want 1: %+v", len(result.Deltas[0].FactOps.Upsert), result.Deltas[0].FactOps.Upsert)
	}

	if result.Deltas[0].FactOps.Upsert[0].Object != "the harbour" {
		t.Errorf("the fact is %+v", result.Deltas[0].FactOps.Upsert[0])
	}

	// And the drop was REPORTED, not swallowed.
	if len(result.Report.Uncertainties) != 1 {
		t.Errorf("the report carries %d uncertainties, want 1: %+v", len(result.Report.Uncertainties), result.Report.Uncertainties)
	}
	if !strings.Contains(result.Report.Uncertainties[0], "evidence not found") {
		t.Errorf("the uncertainty does not say why: %q", result.Report.Uncertainties[0])
	}
}

// TestReconstruct_AClaimWithNoEvidenceIsDropped pins the empty-evidence rule.
//
// A claim that cites nothing supports nothing.
func TestReconstruct_AClaimWithNoEvidenceIsDropped(t *testing.T) {
	model := &fakeModel{claims: map[int][]Claim{
		1: {{Kind: "fact", Subject: "Marin", Predicate: "arrived at", Object: "the harbour"}},
	}}

	result, err := Reconstruct(context.Background(), model, sampleChapters())
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if len(result.Deltas[0].FactOps.Upsert) != 0 {
		t.Errorf("an unevidenced claim was kept: %+v", result.Deltas[0].FactOps.Upsert)
	}

	if len(result.Report.Uncertainties) != 1 {
		t.Fatalf("the report carries %d uncertainties, want 1: %+v", len(result.Report.Uncertainties), result.Report.Uncertainties)
	}

	// The REASON matters: "no evidence" is a different problem from "evidence not
	// found", and an operator reading the report needs to tell them apart.
	if !strings.Contains(result.Report.Uncertainties[0], "no evidence") {
		t.Errorf("the uncertainty does not say the claim cited nothing: %q", result.Report.Uncertainties[0])
	}
}

// TestReconstruct_EvidenceMustAppearVerbatim pins the verbatim rule.
//
// A paraphrase is not evidence: a paraphrase is the model writing prose rather
// than the text speaking.
func TestReconstruct_EvidenceMustAppearVerbatim(t *testing.T) {
	model := &fakeModel{claims: map[int][]Claim{
		1: {{
			Kind:      "fact",
			Subject:   "Marin",
			Predicate: "arrived at",
			Object:    "the harbour",
			Evidence:  []string{"Marin arrived at the harbour."},
		}},
	}}

	result, err := Reconstruct(context.Background(), model, sampleChapters())
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if len(result.Deltas[0].FactOps.Upsert) != 0 {
		t.Errorf("a paraphrased quote was accepted: %+v", result.Deltas[0].FactOps.Upsert)
	}
}

// TestReconstruct_EvidenceMatchesAcrossLineBreaks pins the whitespace rule.
//
// The WORDS are what must match; the layout is not evidence. A quote that
// reproduced the text's wrapping but not its indentation is still the same
// words.
func TestReconstruct_EvidenceMatchesAcrossLineBreaks(t *testing.T) {
	chapters := []Chapter{{
		Number: 1,
		Title:  "The Arrival",
		Text:   "Marin arrived at the harbour\nbefore dawn.",
	}}

	model := &fakeModel{claims: map[int][]Claim{
		1: {{
			Kind:      "fact",
			Subject:   "Marin",
			Predicate: "arrived at",
			Object:    "the harbour",
			Evidence:  []string{"Marin arrived at the harbour before dawn."},
		}},
	}}

	result, err := Reconstruct(context.Background(), model, chapters)
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if len(result.Deltas[0].FactOps.Upsert) != 1 {
		t.Errorf("the claim was dropped across a line break: %+v", result.Deltas[0].FactOps.Upsert)
	}
}

// TestReconstruct_ContradictionsAreKeptNotResolved pins the conflict rule.
//
// A manuscript that says two different things about the same fact keeps BOTH
// readings. Silently choosing one is how a reconstruction becomes a lie.
func TestReconstruct_ContradictionsAreKeptNotResolved(t *testing.T) {
	chapters := sampleChapters()

	model := &fakeModel{claims: map[int][]Claim{
		1: {{
			Kind:      "fact",
			Subject:   "the key",
			Predicate: "is made of",
			Object:    "brass",
			Evidence:  []string{"She carried a brass key."},
		}},
		2: {{
			Kind:      "fact",
			Subject:   "the key",
			Predicate: "is made of",
			Object:    "bone",
			Evidence:  []string{"The key was made of bone, not brass."},
		}},
	}}

	result, err := Reconstruct(context.Background(), model, chapters)
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if len(result.Conflicts) != 1 {
		t.Fatalf("got %d conflicts, want 1: %+v", len(result.Conflicts), result.Conflicts)
	}

	conflict := result.Conflicts[0]
	if conflict.Subject != "the key" || conflict.Predicate != "is made of" {
		t.Errorf("the conflict is %+v", conflict)
	}

	if len(conflict.Readings) != 2 {
		t.Fatalf("the conflict has %d readings, want 2: %+v", len(conflict.Readings), conflict.Readings)
	}

	// BOTH readings are kept.
	objects := map[string]bool{}
	for _, reading := range conflict.Readings {
		objects[reading.Object] = true
	}

	if !objects["brass"] || !objects["bone"] {
		t.Errorf("the readings are %+v, want both brass and bone", conflict.Readings)
	}
}

// TestReconstruct_TheDeltasAreTheSettlersShape pins the shape.
//
// The deltas are the SAME shape the pipeline's settler produces, so the
// reducer that applies a written chapter's state applies a reconstructed one
// unchanged. That is the whole point: the reconstruction plugs into the
// existing machinery rather than duplicating it.
func TestReconstruct_TheDeltasAreTheSettlersShape(t *testing.T) {
	model := &fakeModel{claims: map[int][]Claim{
		1: {{
			Kind:      "fact",
			Subject:   "Marin",
			Predicate: "arrived at",
			Object:    "the harbour",
			Evidence:  []string{"Marin arrived at the harbour before dawn."},
		}},
	}}

	result, err := Reconstruct(context.Background(), model, sampleChapters())
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	delta := result.Deltas[0]

	// It must satisfy the reducer's own validation — the same one a written
	// chapter's delta must satisfy.
	if problems := state.ValidateDelta(*delta); len(problems) > 0 {
		t.Errorf("the delta does not satisfy the reducer: %v", problems)
	}
}

// TestReconstruct_HooksAreOpen pins the hook status.
//
// An imported hook was planted in the manuscript and nothing has resolved it
// yet, so it is OPEN.
func TestReconstruct_HooksAreOpen(t *testing.T) {
	model := &fakeModel{claims: map[int][]Claim{
		1: {{
			Kind:     "hook",
			HookType: "mystery",
			Payoff:   "the key is explained",
			Text:     "She carried a brass key.",
			Evidence: []string{"She carried a brass key."},
		}},
	}}

	result, err := Reconstruct(context.Background(), model, sampleChapters())
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if len(result.Deltas[0].HookOps.Upsert) != 1 {
		t.Fatalf("chapter one has %d hooks, want 1", len(result.Deltas[0].HookOps.Upsert))
	}

	hook := result.Deltas[0].HookOps.Upsert[0]
	if hook.Status != state.HookStatusOpen {
		t.Errorf("the hook's status is %q, want %q", hook.Status, state.HookStatusOpen)
	}
	if hook.StartChapter != 1 {
		t.Errorf("the hook starts at chapter %d, want 1", hook.StartChapter)
	}
}

// TestReconstruct_TheSummaryIsAttached pins the chapter summary.
//
// The summary is one of the seven things the rubric asks for, and it rides on
// the delta's own summary field.
func TestReconstruct_TheSummaryIsAttached(t *testing.T) {
	model := &fakeModel{claims: map[int][]Claim{
		1: {{
			Kind:     "summary",
			Text:     "Marin reached the harbour with a key.",
			Evidence: []string{"Marin arrived at the harbour before dawn."},
		}},
	}}

	result, err := Reconstruct(context.Background(), model, sampleChapters())
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	summary := result.Deltas[0].ChapterSummary
	if summary == nil {
		t.Fatal("the chapter has no summary")
	}
	if summary.Chapter != 1 || summary.Title != "The Arrival" {
		t.Errorf("the summary is %+v", summary)
	}
}

// TestReconstruct_TheContinuationPointIsReported pins the report.
//
// The continuation point is where the book may safely continue, and it is a
// question for the author — so it is REPORTED rather than held as canon.
func TestReconstruct_TheContinuationPointIsReported(t *testing.T) {
	model := &fakeModel{}

	result, err := Reconstruct(context.Background(), model, sampleChapters())
	if err != nil {
		t.Fatalf("Reconstruct: %v", err)
	}

	if result.Report.ContinuationPoint != 3 {
		t.Errorf("the continuation point is %d, want 3", result.Report.ContinuationPoint)
	}
	if result.Report.Chapters != 2 {
		t.Errorf("the report counts %d chapters, want 2", result.Report.Chapters)
	}
}

// TestReconstruct_WithoutAModelIsRefused pins the nil-model case.
func TestReconstruct_WithoutAModelIsRefused(t *testing.T) {
	_, err := Reconstruct(context.Background(), nil, sampleChapters())
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("the error is %v, want ErrNoModel", err)
	}
}

// TestReconstruct_AnEmptyManuscriptIsRefused pins the empty case.
func TestReconstruct_AnEmptyManuscriptIsRefused(t *testing.T) {
	_, err := Reconstruct(context.Background(), &fakeModel{}, nil)
	if !errors.Is(err, ErrNoChapters) {
		t.Fatalf("the error is %v, want ErrNoChapters", err)
	}
}

// TestEvidenceIsVerbatim pins the evidence matcher.
func TestEvidenceIsVerbatim(t *testing.T) {
	text := "Marin arrived at the harbour before dawn."

	if !EvidenceIsVerbatim(text, []string{"Marin arrived at the harbour before dawn."}) {
		t.Error("an exact quote was refused")
	}
	if EvidenceIsVerbatim(text, []string{"Marin arrived at the harbour."}) {
		t.Error("a paraphrase was accepted")
	}
	if EvidenceIsVerbatim(text, nil) {
		t.Error("no quote was accepted")
	}
	if EvidenceIsVerbatim(text, []string{"Marin arrived at the harbour before dawn.", "not in the text"}) {
		t.Error("a set with one bad quote was accepted")
	}
}

// TestDecodeClaims pins the answer parsing.
func TestDecodeClaims(t *testing.T) {
	answer := `[{"kind":"fact","subject":"Marin","predicate":"arrived at","object":"the harbour","chapter":1,"evidence":["Marin arrived."]}]`

	claims, err := DecodeClaims(answer)
	if err != nil {
		t.Fatalf("DecodeClaims: %v", err)
	}

	if len(claims) != 1 {
		t.Fatalf("got %d claims, want 1", len(claims))
	}
	if claims[0].Subject != "Marin" || claims[0].Object != "the harbour" {
		t.Errorf("the claim is %+v", claims[0])
	}
	if len(claims[0].Evidence) != 1 {
		t.Errorf("the claim carries %d quotes", len(claims[0].Evidence))
	}
}

// TestDecodeClaims_ACodeFenceIsAccepted pins the fence tolerance.
func TestDecodeClaims_ACodeFenceIsAccepted(t *testing.T) {
	answer := "```json\n[{\"kind\":\"summary\",\"text\":\"x\",\"evidence\":[\"y\"]}]\n```"

	claims, err := DecodeClaims(answer)
	if err != nil {
		t.Fatalf("DecodeClaims: %v", err)
	}
	if len(claims) != 1 {
		t.Errorf("got %d claims, want 1", len(claims))
	}
}

// TestDecodeClaims_AMalformedAnswerIsAnError pins the malformed case.
//
// A malformed answer is an ERROR, not an empty result: a reconstruction that
// treated it as "nothing found" would report a book it had not read.
func TestDecodeClaims_AMalformedAnswerIsAnError(t *testing.T) {
	for _, answer := range []string{"", "not json", "{unclosed"} {
		if _, err := DecodeClaims(answer); err == nil {
			t.Errorf("DecodeClaims(%q) accepted it", answer)
		}
	}
}
