package style

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeModel is a ModelPort that answers from a script.
//
// It exists because the analysis's own logic — the anchoring rule, the content
// rule, the ordering — is the part that must not be wrong, and it must be
// testable against a model that quotes the source at length.
type fakeModel struct {
	// traits is the answer.
	traits []Trait
	// err is returned when set.
	err error
}

func (f *fakeModel) Analyse(_ context.Context, _ AnalyseRequest) ([]Trait, error) {
	if f.err != nil {
		return nil, f.err
	}

	return f.traits, nil
}

// sampleText is a reference passage.
func sampleText() string {
	return "Marin arrived at the harbour before dawn.\n\n" +
		"The fog sat on the water like something waiting.\n\n" +
		"\"You are late,\" said the ferryman.\n\n" +
		"She did not answer. The brass key was cold in her hand, and she kept her fingers closed around it.\n"
}

// TestAnalyse_EveryTraitMustBeAnchored pins the anchoring rule.
//
// A style claim without a quote is an impression, and an impression is not
// something a writer can act on.
func TestAnalyse_EveryTraitMustBeAnchored(t *testing.T) {
	model := &fakeModel{traits: []Trait{
		{
			Dimension:   DimensionNarrativeDistance,
			Instruction: "Keep the narrator close to the body's sensations.",
			Evidence:    []string{"The brass key was cold in her hand"},
		},
		{
			// The quote is not in the text, so the trait is refused.
			Dimension:   DimensionTone,
			Instruction: "Prefer a wry, distant narrator.",
			Evidence:    []string{"The narrator was wry and distant throughout."},
		},
	}}

	fingerprint, err := Analyse(context.Background(), model, sampleText())
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	if len(fingerprint.Traits) != 1 {
		t.Fatalf("got %d traits, want 1: %+v", len(fingerprint.Traits), fingerprint.Traits)
	}

	if fingerprint.Traits[0].Dimension != DimensionNarrativeDistance {
		t.Errorf("the trait is %+v", fingerprint.Traits[0])
	}

	// And the refusal is COUNTED: an analysis that silently drops the claims it
	// could not anchor looks thorough while having lost them.
	if fingerprint.RejectedTraits != 1 {
		t.Errorf("the fingerprint rejected %d traits, want 1", fingerprint.RejectedTraits)
	}
	if fingerprint.AnchoredTraits != 1 {
		t.Errorf("the fingerprint anchored %d traits, want 1", fingerprint.AnchoredTraits)
	}
}

// TestAnalyse_AQuoteThatIsTheSourceIsRefused pins the content rule.
//
// A style analysis that returns the source's wording is not a style analysis —
// it is a copy wearing a technical vocabulary.
func TestAnalyse_AQuoteThatIsTheSourceIsRefused(t *testing.T) {
	// The quote is IN the text and it is long — so the only rule that can refuse
	// it is the content rule. A quote that were also absent from the text would
	// be refused by the anchoring rule, and the content rule would never be
	// exercised.
	long := strings.Repeat("The fog sat on the water like something waiting. ", 12)

	text := sampleText() + "\n" + long

	model := &fakeModel{traits: []Trait{
		{
			Dimension:   DimensionDiction,
			Instruction: "Favour images that turn the weather into a character.",
			Evidence:    []string{long},
		},
	}}

	fingerprint, err := Analyse(context.Background(), model, text)
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	if len(fingerprint.Traits) != 0 {
		t.Errorf("a trait carrying the source was kept: %+v", fingerprint.Traits)
	}
	if fingerprint.RejectedTraits != 1 {
		t.Errorf("the fingerprint rejected %d traits, want 1", fingerprint.RejectedTraits)
	}
}

// TestAnalyse_ATraitWithNoEvidenceIsRefused pins the empty-evidence rule.
//
// A trait that cites nothing supports nothing.
func TestAnalyse_ATraitWithNoEvidenceIsRefused(t *testing.T) {
	model := &fakeModel{traits: []Trait{
		{Dimension: DimensionTone, Instruction: "Prefer a wry, distant narrator."},
	}}

	fingerprint, err := Analyse(context.Background(), model, sampleText())
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	if len(fingerprint.Traits) != 0 {
		t.Errorf("an unevidenced trait was kept: %+v", fingerprint.Traits)
	}
	if fingerprint.RejectedTraits != 1 {
		t.Errorf("the fingerprint rejected %d traits, want 1", fingerprint.RejectedTraits)
	}
}

// TestAnalyse_AnUnknownDimensionIsRefused pins the dimension rule.
//
// A model cannot introduce a dimension: a trait in an unknown dimension would
// be a claim about something the fingerprint does not describe.
func TestAnalyse_AnUnknownDimensionIsRefused(t *testing.T) {
	model := &fakeModel{traits: []Trait{
		{
			Dimension:   "the_magic_system",
			Instruction: "Describe the magic system.",
			Evidence:    []string{"The brass key was cold in her hand"},
		},
	}}

	fingerprint, err := Analyse(context.Background(), model, sampleText())
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	if len(fingerprint.Traits) != 0 {
		t.Errorf("a trait in an unknown dimension was kept: %+v", fingerprint.Traits)
	}
}

// TestAnalyse_TheDimensionsComeInAStableOrder pins the order.
//
// A fingerprint that reorders itself between runs is a fingerprint a writer
// cannot learn to read.
func TestAnalyse_TheDimensionsComeInAStableOrder(t *testing.T) {
	model := &fakeModel{traits: []Trait{
		{Dimension: DimensionDistinctiveHabits, Instruction: "End on a held image.", Evidence: []string{"The brass key was cold in her hand"}},
		{Dimension: DimensionNarrativeDistance, Instruction: "Stay close to the body.", Evidence: []string{"The brass key was cold in her hand"}},
		{Dimension: DimensionTone, Instruction: "Keep the register low.", Evidence: []string{"The fog sat on the water"}},
	}}

	fingerprint, err := Analyse(context.Background(), model, sampleText())
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	if len(fingerprint.Traits) != 3 {
		t.Fatalf("got %d traits, want 3", len(fingerprint.Traits))
	}

	// The dimension order, not the proposal order.
	want := []string{DimensionNarrativeDistance, DimensionTone, DimensionDistinctiveHabits}
	for index, dimension := range want {
		if fingerprint.Traits[index].Dimension != dimension {
			t.Errorf("trait %d is %q, want %q", index, fingerprint.Traits[index].Dimension, dimension)
		}
	}
}

// TestAnalyse_EvidenceMatchesAcrossLineBreaks pins the whitespace rule.
//
// The WORDS must match; the layout is not evidence.
func TestAnalyse_EvidenceMatchesAcrossLineBreaks(t *testing.T) {
	model := &fakeModel{traits: []Trait{
		{
			Dimension:   DimensionSentenceRhythm,
			Instruction: "Vary the sentence length.",
			Evidence:    []string{"Marin arrived at the harbour before dawn."},
		},
	}}

	fingerprint, err := Analyse(context.Background(), model, sampleText())
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	if len(fingerprint.Traits) != 1 {
		t.Errorf("the trait was dropped: %+v", fingerprint.Traits)
	}
}

// TestAnalyse_WithoutAModelIsRefused pins the nil-model case.
func TestAnalyse_WithoutAModelIsRefused(t *testing.T) {
	_, err := Analyse(context.Background(), nil, sampleText())
	if !errors.Is(err, ErrNoModel) {
		t.Fatalf("the error is %v, want ErrNoModel", err)
	}
}

// TestAnalyse_AnEmptyReferenceIsRefused pins the empty case.
func TestAnalyse_AnEmptyReferenceIsRefused(t *testing.T) {
	_, err := Analyse(context.Background(), &fakeModel{}, "   ")
	if !errors.Is(err, ErrNoText) {
		t.Fatalf("the error is %v, want ErrNoText", err)
	}
}

// TestFingerprint_FormatIsAnOperationalGuide pins the output.
//
// The fingerprint is an INSTRUCTION, not a description: a description of a
// style is admiration, and an instruction is something a writer can act on.
func TestFingerprint_FormatIsAnOperationalGuide(t *testing.T) {
	model := &fakeModel{traits: []Trait{
		{
			Dimension:   DimensionNarrativeDistance,
			Instruction: "Keep the narrator close to the body's sensations.",
			Evidence:    []string{"The brass key was cold in her hand"},
		},
	}}

	fingerprint, err := Analyse(context.Background(), model, sampleText())
	if err != nil {
		t.Fatalf("Analyse: %v", err)
	}

	guide := fingerprint.Format()

	if !strings.Contains(guide, "Keep the narrator close to the body's sensations.") {
		t.Errorf("the guide does not carry the instruction:\n%s", guide)
	}
	if !strings.Contains(guide, DimensionNarrativeDistance) {
		t.Errorf("the guide does not name the dimension:\n%s", guide)
	}
}

// TestDecodeTraits pins the answer parsing.
func TestDecodeTraits(t *testing.T) {
	answer := `[{"dimension":"tone","instruction":"Keep the register low.","evidence":["  The fog sat on the water  "]}]`

	traits, err := DecodeTraits(answer)
	if err != nil {
		t.Fatalf("DecodeTraits: %v", err)
	}

	if len(traits) != 1 {
		t.Fatalf("got %d traits, want 1", len(traits))
	}
	if traits[0].Dimension != DimensionTone {
		t.Errorf("the dimension is %q", traits[0].Dimension)
	}
	if len(traits[0].Evidence) != 1 || traits[0].Evidence[0] != "The fog sat on the water" {
		t.Errorf("the evidence is %+v", traits[0].Evidence)
	}
}

// TestDecodeTraits_AMalformedAnswerIsAnError pins the malformed case.
//
// A malformed answer is an ERROR, not an empty result: an analysis that
// treated it as "nothing found" would report a style it had not read.
func TestDecodeTraits_AMalformedAnswerIsAnError(t *testing.T) {
	for _, answer := range []string{"", "not json", "{unclosed"} {
		if _, err := DecodeTraits(answer); err == nil {
			t.Errorf("DecodeTraits(%q) accepted it", answer)
		}
	}
}

// TestCarriesSourceContent pins the content rule's length.
func TestCarriesSourceContent(t *testing.T) {
	short := Trait{Evidence: []string{"a short quote"}}
	if CarriesSourceContent(short) {
		t.Error("a short quote was treated as the source")
	}

	long := Trait{Evidence: []string{strings.Repeat("x", MaxEvidenceLength+1)}}
	if !CarriesSourceContent(long) {
		t.Error("a long quote was not treated as the source")
	}
}
