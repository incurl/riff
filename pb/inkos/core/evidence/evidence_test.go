package evidence

import (
	"strings"
	"testing"
)

// TestIsVerbatim_AnExactQuoteMatches pins the basic rule.
func TestIsVerbatim_AnExactQuoteMatches(t *testing.T) {
	text := "Marin arrived at the harbour before dawn."

	if !IsVerbatim(text, []string{"Marin arrived at the harbour before dawn."}) {
		t.Error("an exact quote was refused")
	}
}

// TestIsVerbatim_AParaphraseIsRefused pins the paraphrase rule.
//
// A paraphrase is the model writing prose rather than the text speaking, and
// matching one would accept every claim dressed up as a quotation.
func TestIsVerbatim_AParaphraseIsRefused(t *testing.T) {
	text := "Marin arrived at the harbour before dawn."

	if IsVerbatim(text, []string{"Marin arrived at the harbour."}) {
		t.Error("a paraphrase was accepted")
	}
}

// TestIsVerbatim_TheLayoutIsNotEvidence pins the whitespace rule.
//
// The WORDS must match; a quote that reproduced the text's wrapping but not
// its indentation is still the same words.
func TestIsVerbatim_TheLayoutIsNotEvidence(t *testing.T) {
	text := "Marin arrived at the harbour\nbefore dawn."

	if !IsVerbatim(text, []string{"Marin arrived at the harbour before dawn."}) {
		t.Error("a quote that differed only in layout was refused")
	}
}

// TestIsVerbatim_NoQuoteSupportsNothing pins the empty set.
func TestIsVerbatim_NoQuoteSupportsNothing(t *testing.T) {
	if IsVerbatim("Some text.", nil) {
		t.Error("a claim with no quote was accepted")
	}
	if IsVerbatim("Some text.", []string{}) {
		t.Error("a claim with no quote was accepted")
	}
	if IsVerbatim("Some text.", []string{"   "}) {
		t.Error("a claim with a blank quote was accepted")
	}
}

// TestIsVerbatim_EveryQuoteMustMatch pins the set rule.
//
// One bad quote refuses the whole claim: a claim with evidence that does not
// hold is not a claim with partial evidence.
func TestIsVerbatim_EveryQuoteMustMatch(t *testing.T) {
	text := "Marin arrived at the harbour before dawn."

	if IsVerbatim(text, []string{"Marin arrived at the harbour before dawn.", "not in the text"}) {
		t.Error("a set with one bad quote was accepted")
	}
}

// TestNormalize_UnifiesTheLineEndings pins the normalisation.
func TestNormalize_UnifiesTheLineEndings(t *testing.T) {
	got := Normalize("a\r\nb\rc  d")
	if got != "a b c d" {
		t.Errorf("the normalisation gave %q", got)
	}
}

// TestNormalize_CollapsesTheWhitespace pins the collapse.
func TestNormalize_CollapsesTheWhitespace(t *testing.T) {
	if got := Normalize("a\n\n\t b"); got != "a b" {
		t.Errorf("the normalisation gave %q", got)
	}
}

// TestIsVerbatim_ALongQuoteStillMatches pins that the length is not the rule
// here.
//
// The style analysis refuses a LONG quote as content, but that is a DIFFERENT
// rule, in a different package. The evidence matcher only asks whether the
// words are there.
func TestIsVerbatim_ALongQuoteStillMatches(t *testing.T) {
	long := strings.Repeat("The fog sat on the water. ", 50)

	if !IsVerbatim(long, []string{long}) {
		t.Error("a long quote that IS in the text was refused")
	}
}
