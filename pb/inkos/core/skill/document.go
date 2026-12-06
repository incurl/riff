package skill

import (
	"bytes"
	"os"
	"strings"

	pkgerrors "github.com/pkg/errors"
	yaml "go.yaml.in/yaml/v3"
)

// frontMatter is the documented part of a SKILL.md.
//
// Upstream parses it with js-yaml and keeps only these two fields; the body is the
// rest of the file. Unknown keys are ignored rather than refused, which differs from
// the state schemas on purpose: a skill document is prose an author may annotate,
// not a machine contract, and refusing an extra key would reject a working skill.
type frontMatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// ParseDocument parses one SKILL.md.
//
// # The format is a YAML front matter and a body
//
//	---
//	name: inkos-story-review
//	description: Review a chapter against the reader promise.
//	---
//
//	# Story review
//
//	(method…)
//
// # It refuses rather than repairs
//
// A file with no front matter, a missing name or description, an oversized manifest,
// or a front matter that does not parse is an ERROR. Upstream reports exactly these
// as diagnostics and skips the file, and so does the loader — a skill that half
// loaded would tell the model a method exists while giving it no method.
func ParseDocument(path string, content []byte, source Source) (AgentSkill, error) {
	if len(content) > MaxManifestBytes {
		return AgentSkill{}, pkgerrors.Errorf("inkos/skill: %s is larger than the %d-byte limit",
			path, MaxManifestBytes)
	}

	front, body, err := splitFrontMatter(content)
	if err != nil {
		return AgentSkill{}, pkgerrors.Wrapf(err, "inkos/skill: %s", path)
	}

	var header frontMatter
	if err := yaml.Unmarshal(front, &header); err != nil {
		return AgentSkill{}, pkgerrors.Wrapf(err, "inkos/skill: %s: the front matter is not valid YAML", path)
	}

	skill := AgentSkill{
		ID:          DeriveID(header.Name),
		Name:        strings.TrimSpace(header.Name),
		Description: strings.TrimSpace(header.Description),
		Body:        strings.TrimSpace(string(body)),
		Source:      source,
		BaseDir:     path,
	}

	if problems := skill.Validate(); len(problems) > 0 {
		return AgentSkill{}, pkgerrors.Errorf("inkos/skill: %s is not a valid skill: %s",
			path, strings.Join(problems, "; "))
	}

	return skill, nil
}

// LoadFile reads and parses one SKILL.md.
func LoadFile(path string, source Source) (AgentSkill, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return AgentSkill{}, pkgerrors.Wrapf(err, "inkos/skill: could not read %s", path)
	}

	return ParseDocument(path, content, source)
}

// splitFrontMatter separates the YAML block from the body.
//
// The opening delimiter must be the FIRST line: a `---` further down is a horizontal
// rule in the prose, and treating it as a delimiter would swallow the document.
func splitFrontMatter(content []byte) (front, body []byte, err error) {
	// A byte-order mark is common in files edited on Windows.
	trimmed := bytes.TrimPrefix(content, []byte("\ufeff"))

	if !bytes.HasPrefix(trimmed, []byte("---")) {
		return nil, nil, pkgerrors.Errorf("no front matter: the file must begin with ---")
	}

	// Skip the opening delimiter's line.
	firstNewline := bytes.IndexByte(trimmed, '\n')
	if firstNewline < 0 {
		return nil, nil, pkgerrors.Errorf("no front matter: the opening --- has no body")
	}
	remainder := trimmed[firstNewline+1:]

	// Find the closing delimiter on a line of its own.
	offset := 0
	for offset <= len(remainder) {
		lineEnd := bytes.IndexByte(remainder[offset:], '\n')
		var line []byte

		if lineEnd < 0 {
			line = remainder[offset:]
		} else {
			line = remainder[offset : offset+lineEnd]
		}

		if strings.TrimSpace(string(line)) == "---" {
			closing := offset
			if lineEnd >= 0 {
				closing = offset + lineEnd + 1
			}

			return remainder[:offset], remainder[closing:], nil
		}

		if lineEnd < 0 {
			break
		}
		offset += lineEnd + 1
	}

	return nil, nil, pkgerrors.Errorf("no front matter: the closing --- is missing")
}
