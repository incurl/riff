package reconstruct

import (
	"context"
	"encoding/json"
	"strings"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/llm"
)

// LLMModel is a ModelPort backed by a model client.
type LLMModel struct {
	// Client is the model to call.
	Client llm.Client
	// MaxTokens bounds one answer. Zero means the default.
	MaxTokens int
}

// NewLLMModel returns a model port backed by a client.
func NewLLMModel(client llm.Client, maxTokens int) *LLMModel {
	return &LLMModel{Client: client, MaxTokens: maxTokens}
}

// reconstructPrompt is the system prompt for a chapter.
//
// The prompt says the two things that matter: cite the text, and mark what is
// unknown rather than guessing.
const reconstructPrompt = `You are reconstructing the state of an existing manuscript.

Read the chapter and propose the claims it supports.

Rules:
- EVERY claim must carry one or more "evidence" quotes, copied VERBATIM from
  the chapter. A quote that is not in the text will be refused.
- Do not invent canon. If the text does not settle something, leave it out
  rather than guessing.
- A claim of kind "fact" carries subject, predicate and object.
- A claim of kind "hook" carries hookType and payoff: a thread the chapter
  opens and does not close.
- A claim of kind "summary" is one sentence on what happened, and carries no
  subject.
- A claim of kind "conflict" carries subject and predicate: a fact the chapter
  contradicts something else in the manuscript.

Answer with JSON: an array of claims, and nothing else.
[{"kind":"fact","subject":"...","predicate":"...","object":"...","chapter":1,"evidence":["..."]}]`

// Reconstruct proposes the claims a chapter supports.
func (m *LLMModel) Reconstruct(ctx context.Context, request ReconstructRequest) ([]Claim, error) {
	if m.Client == nil {
		return nil, ErrNoModel
	}

	payload, err := json.MarshalIndent(struct {
		Chapter    int    `json:"chapter"`
		Title      string `json:"title"`
		Text       string `json:"text"`
		KnownFacts []any  `json:"known_facts,omitempty"`
		KnownHooks []any  `json:"known_hooks,omitempty"`
	}{
		Chapter: request.Chapter,
		Title:   request.Title,
		Text:    request.Text,
	}, "", "  ")
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/reconstruct: could not encode the request")
	}

	response, err := m.Client.Chat(ctx, []llm.Message{
		{Role: llm.RoleSystem, Content: reconstructPrompt},
		{Role: llm.RoleUser, Content: string(payload)},
	}, llm.Options{MaxTokens: m.maxTokens()}, nil)
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/reconstruct: the reconstruction call failed")
	}

	return DecodeClaims(response.Content)
}

// maxTokens returns the answer ceiling.
func (m *LLMModel) maxTokens() int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}

	return 8192
}

// ReadChapters reads a manuscript's chapters from a folder.
//
// The chapter files are named `0001.md`, and the number in the name IS the
// chapter's number — so the order on disk is the reading order, and the number
// a reader sees is the number the manuscript used.
//
// A file whose name is not a number is skipped rather than guessed at: a
// manuscript with a stray `notes.md` in its chapters folder has a stray file,
// not a chapter.
func ReadChapters(directory string) ([]Chapter, error) {
	return ReadChaptersFrom(nil, directory)
}

// chapterLister is the seam for reading a folder, so the reader can be tested
// without a disk.
type chapterLister interface {
	List(dir string) ([]chapterFile, error)
}

// chapterFile is one file on disk.
type chapterFile struct {
	Name string
	Text string
}

// ReadChaptersFrom reads a manuscript's chapters through a lister.
//
// The lister is the seam that lets the reader's ORDERING and NUMBERING be
// tested without a disk — and the ordering is load-bearing: a manuscript whose
// chapters are renumbered is a manuscript whose facts are attached to the wrong
// chapters.
func ReadChaptersFrom(lister chapterLister, directory string) ([]Chapter, error) {
	if lister == nil {
		return nil, pkgerrors.New("inkos/reconstruct: no lister was configured")
	}

	files, err := lister.List(directory)
	if err != nil {
		return nil, pkgerrors.Wrap(err, "inkos/reconstruct: could not read the chapters")
	}

	chapters := make([]Chapter, 0, len(files))

	for _, file := range files {
		number, ok := chapterNumberFromName(file.Name)
		if !ok {
			continue
		}

		title, ok := chapterTitleFromText(file.Text)
		if !ok {
			title = strings.TrimSpace(file.Name)
		}

		chapters = append(chapters, Chapter{
			Number: number,
			Title:  title,
			Text:   file.Text,
		})
	}

	return chapters, nil
}

// chapterNumberFromName reads the chapter number out of a file name.
//
// The name is `0001.md`, so the number is what is before the extension. A name
// without a number is not a chapter.
func chapterNumberFromName(name string) (int, bool) {
	base := name
	if index := strings.LastIndexByte(base, '.'); index > 0 {
		base = base[:index]
	}

	if base == "" {
		return 0, false
	}

	number := 0
	for _, char := range base {
		if char < '0' || char > '9' {
			return 0, false
		}
		number = number*10 + int(char-'0')
	}

	if number < 1 {
		return 0, false
	}

	return number, true
}

// chapterTitleFromText reads a chapter's title from its first heading.
//
// A chapter with no heading has no title, and the caller falls back to the file
// name — a chapter with no title is still a chapter.
func chapterTitleFromText(text string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		if !strings.HasPrefix(trimmed, "#") {
			return "", false
		}

		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}

		if level > 3 || level >= len(trimmed) || trimmed[level] != ' ' {
			return "", false
		}

		title := strings.TrimSpace(trimmed[level+1:])
		if title == "" {
			return "", false
		}

		return title, true
	}

	return "", false
}
