package skill

import (
	"strings"
	"testing"
)

// TestParseDocument_ReadsTheFrontMatterAndBody pins the format.
func TestParseDocument_ReadsTheFrontMatterAndBody(t *testing.T) {
	content := []byte(`---
name: inkos-story-review
description: Review a chapter against the reader promise.
---

# Story review

Read the chapter, then state what it promised and whether it delivered.
`)

	parsed, err := ParseDocument("SKILL.md", content, SourceBuiltin)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if parsed.ID != "inkos-story-review" {
		t.Errorf("expected the derived id, got %q", parsed.ID)
	}
	if parsed.Description != "Review a chapter against the reader promise." {
		t.Errorf("description not read: %q", parsed.Description)
	}
	if !strings.Contains(parsed.Body, "what it promised") {
		t.Errorf("the body is everything after the front matter, got %q", parsed.Body)
	}
	if strings.Contains(parsed.Body, "name:") {
		t.Errorf("the front matter must not leak into the body: %q", parsed.Body)
	}
	if parsed.Source != SourceBuiltin {
		t.Errorf("expected the builtin source, got %q", parsed.Source)
	}
}

// TestParseDocument_RefusesWhatItCannotRead pins the refusals.
//
// A skill that half loaded is worse than an absent one: the model would be told a
// method exists and handed no method, so every failure here is an ERROR rather than a
// best effort.
func TestParseDocument_RefusesWhatItCannotRead(t *testing.T) {
	tests := []struct {
		name    string
		content string
		expects string
	}{
		{
			name:    "no front matter",
			content: "# Just a document\n",
			expects: "must begin with ---",
		},
		{
			name:    "an unclosed front matter",
			content: "---\nname: x\ndescription: y\n",
			expects: "closing --- is missing",
		},
		{
			name:    "an empty name",
			content: "---\nname: \"\"\ndescription: y\n---\nbody\n",
			expects: "id must not be empty",
		},
		{
			name:    "an empty description",
			content: "---\nname: something\ndescription: \"\"\n---\nbody\n",
			expects: "description must not be empty",
		},
		{
			name:    "a description over the cap",
			content: "---\nname: something\ndescription: " + strings.Repeat("x", MaxDescriptionChars+1) + "\n---\nbody\n",
			expects: "the limit is 1024",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := ParseDocument("SKILL.md", []byte(testCase.content), SourceBuiltin)
			if err == nil {
				t.Fatal("expected a refusal")
			}
			if !strings.Contains(err.Error(), testCase.expects) {
				t.Errorf("expected an error mentioning %q, got %v", testCase.expects, err)
			}
		})
	}
}

// TestParseDocument_ARuleInTheProseIsNotADelimiter pins the delimiter rule.
//
// The closing `---` must be a line of its own inside the front matter. A horizontal
// rule further down the prose would otherwise swallow the document — and the skill
// would load with its method chopped off, which is invisible until a chapter is
// written from a truncated method.
func TestParseDocument_ARuleInTheProseIsNotADelimiter(t *testing.T) {
	content := []byte(`---
name: with-a-rule
description: The body contains a horizontal rule.
---

# Method

---

Still part of the method.
`)

	parsed, err := ParseDocument("SKILL.md", content, SourceBuiltin)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if !strings.Contains(parsed.Body, "Still part of the method") {
		t.Errorf("the body after the rule must be kept, got %q", parsed.Body)
	}
}

// TestParseDocument_RefusesAnOversizedManifest pins the byte ceiling.
func TestParseDocument_RefusesAnOversizedManifest(t *testing.T) {
	oversized := make([]byte, MaxManifestBytes+1)
	for index := range oversized {
		oversized[index] = 'x'
	}

	if _, err := ParseDocument("SKILL.md", oversized, SourceExternal); err == nil {
		t.Fatal("an oversized manifest must be refused")
	}
}

// TestDeriveID pins the handle derivation, which every `@skill` request depends on.
func TestDeriveID(t *testing.T) {
	tests := map[string]string{
		"inkos-story-review": "inkos-story-review",
		"InkOS Story Review": "inkos-story-review",
		"  inkos   review  ": "inkos-review",
		"@inkos/imitation":   "inkos-imitation",
		"中文":                 "",
	}

	for input, expected := range tests {
		if got := DeriveID(input); got != expected {
			t.Errorf("DeriveID(%q) = %q, expected %q", input, got, expected)
		}
	}
}
