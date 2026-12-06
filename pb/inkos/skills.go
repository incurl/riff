package inkos

import (
	"embed"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/incurl/riff/pb/inkos/core/skill"
)

// builtinSkills holds the skill documents this module ships.
//
// They are embedded rather than read from disk so a builtin skill cannot be half
// deployed: the binary either carries the method or the skill does not exist. An
// operator's own skills live in the book's workspace, where `git diff` shows them.
//
//go:embed skills/*.md
var builtinSkills embed.FS

// loadBuiltinSkills parses every embedded skill document.
//
// A document that does not parse is LOGGED AND SKIPPED rather than fatal. That is
// upstream's behaviour (the loader collects diagnostics), and it is the right one
// here: a broken skill costs one method, while a module that refused to boot would
// cost the author their book.
func loadBuiltinSkills() *skill.Registry {
	entries, err := fs.ReadDir(builtinSkills, "skills")
	if err != nil {
		slog.Warn("inkos: no builtin skills could be read", slog.Any("error", err))
		return skill.NewRegistry(nil)
	}

	declared := make([]skill.AgentSkill, 0, len(entries))

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}

		path := "skills/" + entry.Name()
		content, readErr := builtinSkills.ReadFile(path)
		if readErr != nil {
			slog.Warn("inkos: a builtin skill could not be read", slog.String("path", path), slog.Any("error", readErr))
			continue
		}

		parsed, parseErr := skill.ParseDocument(path, content, skill.SourceBuiltin)
		if parseErr != nil {
			slog.Warn("inkos: a builtin skill could not be parsed", slog.String("path", path), slog.Any("error", parseErr))
			continue
		}

		declared = append(declared, parsed)
	}

	return skill.NewRegistry(declared)
}

// Skills returns the module's skill registry.
func (m *Module) Skills() *skill.Registry { return m.skills }
