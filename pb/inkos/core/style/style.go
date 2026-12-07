// Package style analyses a reference text and produces a style fingerprint.
//
// # IT EXTRACTS CRAFT, NOT CONTENT
//
// The whole point of the package is what it REFUSES to carry over. A style
// analysis that returns the source's names, its wording, its scene order or its
// recognisable passages is not a style analysis — it is a copy wearing a
// technical vocabulary, and a book written from it is a costume.
//
// So the fingerprint holds TRANSFERABLE features: how far the narrator stands
// from the action, how the sentences move, how the dialogue carries subtext,
// which details the prose chooses to notice, how the paragraphs are shaped.
//
// # EVERY CLAIM IS ANCHORED TO A QUOTE
//
// A style claim without a quote is an impression. So every claim carries the
// exact words it rests on, and a quote that does not appear VERBATIM in the
// source is refused — the same rule the reconstruction uses, and for the same
// reason: a claim about a text is either supported by the text or it is
// invention.
//
// # THE FINGERPRINT IS AN INSTRUCTION, NOT A DESCRIPTION
//
// The output is a set of positive instructions ("keep the narrator close to
// the body"), not a set of observations. A description of a style is
// admiration; an instruction is something a writer can act on, and it is what
// makes the new work read coherently rather than as a sentence-by-sentence
// costume.
package style

import (
	"context"
	"encoding/json"
	"strings"

	pkgerrors "github.com/pkg/errors"
)

// The eight dimensions upstream names.
//
// They are the dimensions of PROSE, not of plot — the analysis lens has a
// separate list for story structure, and a style fingerprint is not a plot
// summary.
const (
	// DimensionNarrativeDistance is how close the narrator stands to the action.
	DimensionNarrativeDistance = "narrative_distance"
	// DimensionTone is the register the prose holds.
	DimensionTone = "tone"
	// DimensionDialogue is how the dialogue behaves.
	DimensionDialogue = "dialogue"
	// DimensionDetailSelection is which details the prose chooses to notice.
	DimensionDetailSelection = "detail_selection"
	// DimensionTransitions is how the prose moves between moments.
	DimensionTransitions = "transitions"
	// DimensionSentenceRhythm is how the sentences move.
	DimensionSentenceRhythm = "sentence_rhythm"
	// DimensionParagraphRhythm is how the paragraphs are shaped.
	DimensionParagraphRhythm = "paragraph_rhythm"
	// DimensionDiction is the word choice.
	DimensionDiction = "diction"
	// DimensionEmotionalExternalization is how the prose shows feeling.
	DimensionEmotionalExternalization = "emotional_externalization"
	// DimensionDistinctiveHabits is the habits that make the prose its own.
	DimensionDistinctiveHabits = "distinctive_habits"
)

// Dimensions is every dimension the fingerprint covers.
//
// It is a slice rather than a map so the fingerprint has a STABLE ORDER: a
// fingerprint that reorders itself between runs is a fingerprint a writer
// cannot learn to read.
var Dimensions = []string{
	DimensionNarrativeDistance,
	DimensionTone,
	DimensionDialogue,
	DimensionDetailSelection,
	DimensionTransitions,
	DimensionSentenceRhythm,
	DimensionParagraphRhythm,
	DimensionDiction,
	DimensionEmotionalExternalization,
	DimensionDistinctiveHabits,
}

// Trait is one transferable feature of the prose.
//
// It is an INSTRUCTION: "prefer short declaratives after a long sentence"
// rather than "the prose uses short declaratives". A description of a style is
// admiration; an instruction is something a writer can act on.
type Trait struct {
	// Dimension is which dimension the trait belongs to.
	Dimension string `json:"dimension"`
	// Instruction is what a writer should do.
	Instruction string `json:"instruction"`
	// Evidence is the exact quotes from the source that support it.
	Evidence []string `json:"evidence"`
}

// Fingerprint is the analysed style.
//
// It is the thing a writer consults, and it deliberately holds no names, no
// wording and no scene order.
type Fingerprint struct {
	// Traits are the transferable features.
	Traits []Trait `json:"traits"`
	// AnchoredTraits is how many of them carry evidence.
	AnchoredTraits int `json:"anchoredTraits"`
	// RejectedTraits is how many claims the source did not support.
	//
	// It is REPORTED: an analysis that silently drops the claims it could not
	// anchor looks thorough while having lost them.
	RejectedTraits int `json:"rejectedTraits"`
}

// TraitFor returns the traits of one dimension.
func (f Fingerprint) TraitFor(dimension string) []Trait {
	traits := make([]Trait, 0, len(f.Traits))
	for _, trait := range f.Traits {
		if trait.Dimension == dimension {
			traits = append(traits, trait)
		}
	}

	return traits
}

// ModelPort is the seam between the analysis and the model.
//
// # WHY IT IS AN INTERFACE
//
// The analysis's own logic — refusing an unanchored claim, refusing a claim
// that carries the source's content, ordering the fingerprint — is pure and
// must be testable without a model. The model is the part that READS the text
// and proposes traits.
//
// A seam that is an interface is what makes the analysis testable at all: the
// rules that keep a style analysis from becoming a copy are the rules that
// cannot be tested against a model that quotes the source at length.
type ModelPort interface {
	// Analyse proposes the traits the text supports.
	//
	// The traits are a PROPOSAL: the analysis validates every one of them
	// against the text before it becomes part of a fingerprint.
	Analyse(ctx context.Context, request AnalyseRequest) ([]Trait, error)
}

// AnalyseRequest asks a model what the text's style is.
type AnalyseRequest struct {
	// Text is the reference prose.
	Text string
	// Dimensions are the dimensions to analyse.
	Dimensions []string
}

// Analyse reads a reference text and produces its style fingerprint.
//
// # EVERY TRAIT MUST BE ANCHORED
//
// A trait whose quote does not appear VERBATIM in the text is REFUSED, and the
// refusal is counted and reported. A trait with no evidence at all is refused
// too: a trait that cites nothing supports nothing.
//
// # THE SOURCE'S CONTENT IS REFUSED TOO
//
// A trait that carries the source's names, its distinctive wording or its
// scene order is not a transferable feature — it is the source, and a
// fingerprint carrying it turns a new book into a copy. So a trait whose text
// quotes the source at length is refused as CONTENT, not as craft.
//
// The rule is a length, because "long" is the operative thing: a short
// concrete phrase can be evidence for a rhythm claim, while a paragraph of the
// source's wording is the source.
func Analyse(ctx context.Context, model ModelPort, text string) (Fingerprint, error) {
	if model == nil {
		return Fingerprint{}, ErrNoModel
	}

	if strings.TrimSpace(text) == "" {
		return Fingerprint{}, ErrNoText
	}

	proposed, err := model.Analyse(ctx, AnalyseRequest{
		Text:       text,
		Dimensions: Dimensions,
	})
	if err != nil {
		return Fingerprint{}, pkgerrors.Wrap(err, "inkos/style: the analysis call failed")
	}

	fingerprint := Fingerprint{}

	for _, trait := range proposed {
		if trait.Dimension == "" || strings.TrimSpace(trait.Instruction) == "" {
			fingerprint.RejectedTraits++
			continue
		}

		if !IsKnownDimension(trait.Dimension) {
			fingerprint.RejectedTraits++
			continue
		}

		// A trait that quotes the source at length is the source, not the craft.
		if CarriesSourceContent(trait) {
			fingerprint.RejectedTraits++
			continue
		}

		if len(trait.Evidence) == 0 {
			fingerprint.RejectedTraits++
			continue
		}

		if !EvidenceIsVerbatim(text, trait.Evidence) {
			fingerprint.RejectedTraits++
			continue
		}

		fingerprint.Traits = append(fingerprint.Traits, trait)
		fingerprint.AnchoredTraits++
	}

	// The dimensions come in a stable order, and within a dimension the traits
	// keep the order they were proposed in.
	fingerprint.Traits = orderTraits(fingerprint.Traits)

	return fingerprint, nil
}

// IsKnownDimension reports whether a dimension is one the fingerprint covers.
//
// A model cannot invent a dimension: a trait in an unknown dimension would be
// a claim about something the fingerprint does not describe.
func IsKnownDimension(dimension string) bool {
	for _, known := range Dimensions {
		if known == dimension {
			return true
		}
	}

	return false
}

// MaxEvidenceLength is the longest a quote may be and still be evidence.
//
// A short concrete phrase can be evidence for a rhythm claim. A paragraph of
// the source's wording is the source, and a fingerprint carrying it turns a new
// book into a copy.
const MaxEvidenceLength = 240

// CarriesSourceContent reports whether a trait quotes the source at length.
//
// It is a LENGTH, because length is what separates "the prose favours short
// declaratives after a long sentence" from "here is the source's sentence".
func CarriesSourceContent(trait Trait) bool {
	for _, quote := range trait.Evidence {
		if len([]rune(quote)) > MaxEvidenceLength {
			return true
		}
	}

	return false
}

// EvidenceIsVerbatim reports whether every quote appears in the text.
//
// The WORDS must match; the layout is not evidence. A quote that reproduced the
// text's wrapping but not its indentation is still the same words.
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
func NormalizeEvidenceText(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")

	return strings.Join(strings.Fields(value), " ")
}

// orderTraits puts the traits into the fingerprint's dimension order.
//
// The order is stable because a fingerprint that reorders itself between runs
// is a fingerprint a writer cannot learn to read.
func orderTraits(traits []Trait) []Trait {
	ordered := make([]Trait, 0, len(traits))

	for _, dimension := range Dimensions {
		for _, trait := range traits {
			if trait.Dimension == dimension {
				ordered = append(ordered, trait)
			}
		}
	}

	return ordered
}

// The refusals an analysis can make.
var (
	// ErrNoModel means the analysis had no model to call.
	ErrNoModel = pkgerrors.New("inkos/style: no model was configured")
	// ErrNoText means the reference was empty.
	ErrNoText = pkgerrors.New("inkos/style: the reference text is empty")
)

// DecodeTraits decodes the model's answer.
//
// A malformed answer is an ERROR, not an empty result: an analysis that
// treated it as "nothing found" would report a style it had not read.
func DecodeTraits(answer string) ([]Trait, error) {
	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return nil, pkgerrors.New("inkos/style: the model returned nothing")
	}

	var traits []Trait
	if err := json.Unmarshal([]byte(StripCodeFences(trimmed)), &traits); err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/style: the model's answer was not valid JSON")
	}

	for index := range traits {
		traits[index].Dimension = strings.TrimSpace(traits[index].Dimension)
		traits[index].Instruction = strings.TrimSpace(traits[index].Instruction)

		evidence := make([]string, 0, len(traits[index].Evidence))
		for _, quote := range traits[index].Evidence {
			if trimmed := strings.TrimSpace(quote); trimmed != "" {
				evidence = append(evidence, trimmed)
			}
		}
		traits[index].Evidence = evidence
	}

	return traits, nil
}

// StripCodeFences removes a Markdown code fence around a JSON answer.
func StripCodeFences(value string) string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}

	trimmed = strings.TrimPrefix(trimmed, "```")

	if index := strings.IndexByte(trimmed, '\n'); index >= 0 {
		first := strings.TrimSpace(trimmed[:index])
		if first == "" || !strings.ContainsAny(first, "{[") {
			trimmed = trimmed[index+1:]
		}
	}

	trimmed = strings.TrimSuffix(strings.TrimSpace(trimmed), "```")

	return strings.TrimSpace(trimmed)
}

// Format renders the fingerprint as an operational guide.
//
// It is what a writer reads, so it is plain prose with the instructions in the
// order the dimensions come in — and it carries NO source text beyond the short
// quotes that anchor each claim.
func (f Fingerprint) Format() string {
	var builder strings.Builder

	builder.WriteString("# Style guide\n\n")

	for _, dimension := range Dimensions {
		traits := f.TraitFor(dimension)
		if len(traits) == 0 {
			continue
		}

		builder.WriteString("## " + dimension + "\n\n")
		for _, trait := range traits {
			builder.WriteString("- " + trait.Instruction + "\n")
		}
		builder.WriteString("\n")
	}

	return builder.String()
}
