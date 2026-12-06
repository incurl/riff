package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/inkos/core/fsatomic"
)

// The book's on-disk paths, relative to the book directory.
//
// They are upstream's, character for character, because the whole point of the
// layout is that a book directory is portable between InkOS and this port — and
// that an author can `git init` it and diff it.
const (
	// StateDir holds the AUTHORITATIVE JSON.
	StateDir = "story/state"
	// ManifestPath, CurrentStatePath, HooksPath and ChapterSummariesPath are the
	// four truth files.
	ManifestPath         = StateDir + "/manifest.json"
	CurrentStatePath     = StateDir + "/current_state.json"
	HooksPath            = StateDir + "/hooks.json"
	ChapterSummariesPath = StateDir + "/chapter_summaries.json"

	// The DERIVED Markdown projections. Written by Save, never read back.
	CurrentStateProjection     = "story/current_state.md"
	PendingHooksProjection     = "story/pending_hooks.md"
	ChapterSummariesProjection = "story/chapter_summaries.md"

	// snapshotsDir holds the per-chapter runtime snapshots.
	snapshotsDir = "story/snapshots"
)

// ErrNoState reports that the book has no state files yet.
//
// It is distinguishable on purpose: a fresh book needs CreateInitial, while a book
// that HAD state and cannot be read is a corruption the caller must not paper over
// by re-initialising — that would silently discard the book's truth.
var ErrNoState = pkgerrors.Errorf("inkos/state: the book has no state yet")

// Store reads and writes one book's authoritative state.
//
// It holds only the book directory: resolving that directory from a book id and
// the instance's data directory is the ADAPTER's job, which is what keeps this
// package free of PocketBase paths.
type Store struct {
	bookDir string
}

// NewStore returns a store for one book directory.
func NewStore(bookDir string) *Store {
	return &Store{bookDir: bookDir}
}

// BookDir returns the directory this store reads and writes.
func (s *Store) BookDir() string { return s.bookDir }

// Load reads the four truth files, validating them.
//
// The Markdown projections are deliberately NOT read: they are derived, and
// treating one as an input would make a stale projection authoritative.
func (s *Store) Load() (Snapshot, error) {
	manifest, err := readFileAs[Manifest](s.path(ManifestPath))
	if err != nil {
		return Snapshot{}, err
	}
	currentState, err := readFileAs[CurrentStateState](s.path(CurrentStatePath))
	if err != nil {
		return Snapshot{}, err
	}
	hooks, err := readFileAs[HooksState](s.path(HooksPath))
	if err != nil {
		return Snapshot{}, err
	}
	summaries, err := readFileAs[ChapterSummariesState](s.path(ChapterSummariesPath))
	if err != nil {
		return Snapshot{}, err
	}

	snapshot := Snapshot{
		Manifest:         manifest,
		CurrentState:     currentState,
		Hooks:            hooks,
		ChapterSummaries: summaries,
	}

	if issues := Validate(snapshot); len(issues) > 0 {
		return Snapshot{}, invalidError("persisted runtime state", issues)
	}

	return snapshot, nil
}

// Save validates and writes the four truth files and their three projections as
// ONE transaction.
//
// Writing them separately would let a crash leave a manifest saying chapter 7
// beside a current_state saying 6 — a book that cannot be read and cannot be
// trusted, which is exactly what the atomic set prevents.
func (s *Store) Save(snapshot Snapshot) error {
	if issues := Validate(snapshot); len(issues) > 0 {
		return invalidError("runtime state save", issues)
	}

	language := snapshot.Manifest.Language

	writes := []fsatomic.Write{
		{Path: ManifestPath, Data: mustJSON(snapshot.Manifest)},
		{Path: CurrentStatePath, Data: mustJSON(snapshot.CurrentState)},
		{Path: HooksPath, Data: mustJSON(snapshot.Hooks)},
		{Path: ChapterSummariesPath, Data: mustJSON(snapshot.ChapterSummaries)},
		{Path: CurrentStateProjection, Data: []byte(RenderCurrentState(snapshot.CurrentState, language))},
		{Path: PendingHooksProjection, Data: []byte(RenderHooks(snapshot.Hooks, language))},
		{Path: ChapterSummariesProjection, Data: []byte(RenderChapterSummaries(snapshot.ChapterSummaries, language))},
	}

	if err := fsatomic.Commit(s.bookDir, writes, nil); err != nil {
		return pkgerrors.Wrap(err, "inkos/state: could not save the state")
	}

	return nil
}

// CreateInitial writes a fresh book's state and returns it.
//
// Chapter 0 with no facts, hooks or summaries is upstream's starting point: the
// first delta is chapter 1, which is one past zero, so the reducer's gap guard
// passes.
func (s *Store) CreateInitial(language Language, hooks []HookRecord) (Snapshot, error) {
	if !language.Valid() {
		return Snapshot{}, pkgerrors.Errorf("inkos/state: language must be zh or en, got %q", language)
	}
	if hooks == nil {
		hooks = []HookRecord{}
	}

	snapshot := Snapshot{
		Manifest: Manifest{
			SchemaVersion:      SchemaVersion,
			Language:           language,
			LastAppliedChapter: 0,
			ProjectionVersion:  1,
		},
		CurrentState:     CurrentStateState{Chapter: 0, Facts: []CurrentStateFact{}},
		Hooks:            HooksState{Hooks: hooks},
		ChapterSummaries: ChapterSummariesState{Rows: []ChapterSummaryRow{}},
	}

	if err := s.Save(snapshot); err != nil {
		return Snapshot{}, err
	}

	return snapshot, nil
}

// LoadAtChapter reads the snapshot taken at the END of a chapter.
//
// This is the rollback path: a chapter's snapshot is the state as it stood BEFORE
// that chapter's delta was applied, so restoring it undoes the chapter. A
// snapshot whose files are not all present is an error, not a partial restore — a
// half-restored book is worse than a refused one.
func (s *Store) LoadAtChapter(chapter int) (Snapshot, error) {
	directory := filepath.Join(s.bookDir, snapshotsDir, fmt.Sprint(chapter), "state")

	manifest, err := readFileAs[Manifest](filepath.Join(directory, "manifest.json"))
	if err != nil {
		return Snapshot{}, pkgerrors.Wrapf(err, "inkos/state: no snapshot at chapter %d", chapter)
	}
	currentState, err := readFileAs[CurrentStateState](filepath.Join(directory, "current_state.json"))
	if err != nil {
		return Snapshot{}, pkgerrors.Wrapf(err, "inkos/state: the snapshot at chapter %d is incomplete", chapter)
	}
	hooks, err := readFileAs[HooksState](filepath.Join(directory, "hooks.json"))
	if err != nil {
		return Snapshot{}, pkgerrors.Wrapf(err, "inkos/state: the snapshot at chapter %d is incomplete", chapter)
	}
	summaries, err := readFileAs[ChapterSummariesState](filepath.Join(directory, "chapter_summaries.json"))
	if err != nil {
		return Snapshot{}, pkgerrors.Wrapf(err, "inkos/state: the snapshot at chapter %d is incomplete", chapter)
	}

	snapshot := Snapshot{Manifest: manifest, CurrentState: currentState, Hooks: hooks, ChapterSummaries: summaries}
	if issues := Validate(snapshot); len(issues) > 0 {
		return Snapshot{}, invalidError(fmt.Sprintf("runtime snapshot at chapter %d", chapter), issues)
	}

	return snapshot, nil
}

// SaveSnapshot writes the four truth files into a chapter's snapshot directory.
//
// The caller takes this BEFORE applying the chapter's delta, so LoadAtChapter
// returns the world as it was before that chapter — which is what makes a
// rollback recover the PREVIOUS chapter's truth rather than this one's.
func (s *Store) SaveSnapshot(chapter int, snapshot Snapshot) error {
	if issues := Validate(snapshot); len(issues) > 0 {
		return invalidError(fmt.Sprintf("runtime snapshot at chapter %d", chapter), issues)
	}

	prefix := filepath.Join(snapshotsDir, fmt.Sprint(chapter), "state")
	writes := []fsatomic.Write{
		{Path: filepath.Join(prefix, "manifest.json"), Data: mustJSON(snapshot.Manifest)},
		{Path: filepath.Join(prefix, "current_state.json"), Data: mustJSON(snapshot.CurrentState)},
		{Path: filepath.Join(prefix, "hooks.json"), Data: mustJSON(snapshot.Hooks)},
		{Path: filepath.Join(prefix, "chapter_summaries.json"), Data: mustJSON(snapshot.ChapterSummaries)},
	}

	if err := fsatomic.Commit(s.bookDir, writes, nil); err != nil {
		return pkgerrors.Wrap(err, "inkos/state: could not write the snapshot")
	}

	return nil
}

// path resolves a relative path inside the book directory.
func (s *Store) path(relative string) string {
	return filepath.Join(s.bookDir, filepath.FromSlash(relative))
}

// readFileAs reads one file strictly, reporting a missing state as ErrNoState.
func readFileAs[T any](path string) (T, error) {
	var value T

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return value, pkgerrors.Wrapf(ErrNoState, "%s is missing", path)
		}
		return value, pkgerrors.Wrapf(err, "inkos/state: could not read %s", path)
	}

	if err := DecodeStrict(data, &value); err != nil {
		return value, pkgerrors.Wrap(err, path)
	}

	return value, nil
}

// mustJSON renders a value the way upstream writes it: two-space indent, no HTML
// escaping, and a trailing newline.
//
// # Why the encoder and not json.MarshalIndent
//
// Go's default JSON encoder escapes <, > and & as \u003c, \u003e and \u0026.
// JavaScript's JSON.stringify does not. Book prose and summaries routinely contain
// those characters, so the default would make every save produce a diff on lines
// nobody changed — in a directory whose whole purpose is a reviewable git history.
func mustJSON(value any) []byte {
	var buffer bytes.Buffer

	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")

	if err := encoder.Encode(value); err != nil {
		// The values written here are structs of strings and ints; an encoding
		// failure would be a programming error, and writing a half-encoded file
		// would be worse than aborting.
		panic(fmt.Sprintf("inkos/state: could not encode state: %v", err))
	}

	return buffer.Bytes()
}

// invalidError formats validation issues the way upstream reports a load failure.
func invalidError(label string, issues []Issue) error {
	summary := make([]string, 0, len(issues))
	for _, issue := range issues {
		summary = append(summary, issue.String())
	}

	return pkgerrors.Errorf("inkos/state: invalid %s: %s", label, strings.Join(summary, ", "))
}
