// Package skill is InkOS's declarative skill registry.
//
// # What a "skill" is here
//
// A skill is a MARKDOWN DOCUMENT WITH FRONT MATTER — a name, a description and a body
// of professional method — not a function. That is upstream's model
// (`packages/core/src/skills/`): the harness tells the model which skills exist, the
// model chooses one, and the skill's body becomes part of how the work is
// approached. A skill therefore grants NO permission and performs NO write; it is
// knowledge, and the capability actions are what change anything.
//
// The registry's whole job is the other half: deciding which skills are AVAILABLE to
// a request, which were explicitly requested, which were requested and do not exist,
// and which the operator has disabled. Upstream returns all four in one resolution
// (`resolveSkills`), and the distinction matters — a requested-but-missing skill must
// be reported, not silently ignored, because the caller asked for a method it is not
// getting.
//
// # Ported from
//
//	types.ts      the AgentSkill shape and its limits
//	registry.ts   the resolution rules
//	external-loader.ts  the SKILL.md parser and its byte limits
package skill

import (
	"fmt"
	"strings"
)

// Source says where a skill came from.
type Source string

// The four sources, upstream's enum.
const (
	// SourceBuiltin ships with the module.
	SourceBuiltin Source = "builtin"
	// SourceProject lives in the book's own workspace.
	SourceProject Source = "project"
	// SourceUser belongs to the account.
	SourceUser Source = "user"
	// SourceExternal is anything else an operator points at.
	SourceExternal Source = "external"
)

// Valid reports whether the value is one upstream's enum accepts.
func (s Source) Valid() bool {
	switch s {
	case SourceBuiltin, SourceProject, SourceUser, SourceExternal:
		return true
	}
	return false
}

// The limits from `external-loader.ts`.
const (
	// MaxNameChars caps a skill's name.
	MaxNameChars = 64
	// MaxDescriptionChars caps its description.
	MaxDescriptionChars = 1024
	// MaxManifestBytes caps the whole SKILL.md.
	//
	// Upstream's number, kept because it is a real bound on what an operator's file can
	// cost to read: a skill is a page of method, not a library.
	MaxManifestBytes = 2 * 1024 * 1024
)

// AgentSkill is one declared skill.
type AgentSkill struct {
	// ID is the normalised handle a request uses to force the skill.
	ID string
	// Name is the human name from the front matter.
	Name string
	// Description is what the model reads to decide whether to use it.
	Description string
	// Body is the method itself: everything after the front matter.
	Body string
	// Source is where the skill came from.
	Source Source
	// BaseDir is the directory the skill was loaded from, when it has one.
	BaseDir string
}

// Validate reports every problem with a skill.
//
// The constraints are upstream's Zod schema: a non-empty id, name and description
// within their caps, a description under its cap, and a known source. A skill that
// fails these is REFUSED rather than repaired — a truncated description would change
// what the model believes the skill does.
func (s AgentSkill) Validate() []string {
	var problems []string

	if strings.TrimSpace(s.ID) == "" {
		problems = append(problems, "id must not be empty")
	}
	if strings.TrimSpace(s.Name) == "" {
		problems = append(problems, "name must not be empty")
	}
	if length := len([]rune(s.Name)); length > MaxNameChars {
		problems = append(problems, fmt.Sprintf("name is %d characters, the limit is %d", length, MaxNameChars))
	}
	if strings.TrimSpace(s.Description) == "" {
		problems = append(problems, "description must not be empty")
	}
	if length := len([]rune(s.Description)); length > MaxDescriptionChars {
		problems = append(problems, fmt.Sprintf("description is %d characters, the limit is %d",
			length, MaxDescriptionChars))
	}
	if !s.Source.Valid() {
		problems = append(problems, fmt.Sprintf("source %q is not builtin, project, user or external", s.Source))
	}

	return problems
}

// NormalizeID renders a skill id the way lookups expect it.
//
// Upstream normalises on both sides of the map, so a request for "  InkOS-Story " and
// a declaration of "inkos-story" meet. Without it a skill would be present and
// invisible at the same time — the worst kind of configuration bug, because the
// directory listing says it is there.
func NormalizeID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}

// DeriveID turns a skill's name into its handle.
//
// The front matter in upstream's files carries only `name` and `description`, so the
// id is derived: lower-case, with runs of non-alphanumerics collapsed to a single
// dash. That is stable across loads, which is what a caller's `@skill-name` needs.
func DeriveID(name string) string {
	var builder strings.Builder

	lastDash := true
	for _, char := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9'):
			builder.WriteRune(char)
			lastDash = false
		case !lastDash:
			builder.WriteByte('-')
			lastDash = true
		default:
			// Leading or repeated separators are dropped.
		}
	}

	return strings.Trim(builder.String(), "-")
}
