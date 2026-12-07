// Package evidence matches a model's quotes against the text they claim to
// come from.
//
// # WHY IT IS ITS OWN PACKAGE
//
// The reconstruction and the style analysis make the SAME promise to their
// callers: a claim about a text is either supported by the text or it is
// invention. Both enforce it with the same rule, and two copies of a rule that
// must not drift are two rules.
//
// So the rule lives here, once, and both packages call it.
//
// # THE WORDS MUST MATCH; THE LAYOUT IS NOT EVIDENCE
//
// A quote that reproduced the text's wrapping but not its indentation is still
// the same words. So the match is on the whitespace-normalised text: the line
// endings are unified and the runs of whitespace collapse.
//
// A PARAPHRASE IS NOT EVIDENCE. A paraphrase is the model writing prose rather
// than the text speaking, and matching one would accept every claim dressed
// up as a quotation.
package evidence

import "strings"

// IsVerbatim reports whether every quote appears in the text.
//
// It returns false for an empty set of quotes: a claim that cites nothing
// supports nothing, and the caller has to be able to tell that case from a
// claim whose quote happens to be missing.
func IsVerbatim(text string, quotes []string) bool {
	if len(quotes) == 0 {
		return false
	}

	normalised := Normalize(text)

	for _, quote := range quotes {
		if strings.TrimSpace(quote) == "" {
			return false
		}

		if !strings.Contains(normalised, Normalize(quote)) {
			return false
		}
	}

	return true
}

// Normalize puts a text into the form the evidence match uses.
//
// The line endings are unified and the runs of whitespace collapse.
func Normalize(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")

	return strings.Join(strings.Fields(value), " ")
}
