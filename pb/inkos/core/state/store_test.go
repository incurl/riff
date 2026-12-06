package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStore_CreateThenLoadRoundTrips pins the basic contract: what Save writes,
// Load reads back unchanged.
func TestStore_CreateThenLoadRoundTrips(t *testing.T) {
	bookDir := t.TempDir()
	store := NewStore(bookDir)

	created, err := store.CreateInitial(LanguageZH, []HookRecord{{
		HookID: "h1", StartChapter: 1, Type: "mystery", Status: HookStatusOpen,
		LastAdvancedChapter: 1, ExpectedPayoff: "the letter is read", Notes: "",
	}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if loaded.Manifest != created.Manifest {
		t.Errorf("manifest changed: %+v != %+v", loaded.Manifest, created.Manifest)
	}
	if len(loaded.Hooks.Hooks) != 1 || loaded.Hooks.Hooks[0].HookID != "h1" {
		t.Errorf("the hook did not survive the round trip: %+v", loaded.Hooks)
	}
}

// TestStore_WritesTheFilesUpstreamWrites pins the LAYOUT: these exact seven
// relative paths, because a book directory has to be portable between InkOS and
// this port and reviewable with `git diff`.
func TestStore_WritesTheFilesUpstreamWrites(t *testing.T) {
	bookDir := t.TempDir()
	if _, err := NewStore(bookDir).CreateInitial(LanguageEN, nil); err != nil {
		t.Fatalf("create: %v", err)
	}

	found := make(map[string]bool)
	err := filepath.Walk(bookDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		relative, relErr := filepath.Rel(bookDir, path)
		if relErr != nil {
			return relErr
		}
		found[filepath.ToSlash(relative)] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	for _, expected := range []string{
		ManifestPath,
		CurrentStatePath,
		HooksPath,
		ChapterSummariesPath,
		CurrentStateProjection,
		PendingHooksProjection,
		ChapterSummariesProjection,
	} {
		if !found[expected] {
			t.Errorf("missing %s; the book layout must match upstream's", expected)
		}
	}

	if len(found) != 7 {
		t.Errorf("expected exactly 7 files, got %d: %v", len(found), found)
	}

	// A committed transaction must not leave its directory behind, or every save
	// would litter the book the author is committing.
	for path := range found {
		if strings.Contains(path, ".inkos-file-txn-") {
			t.Errorf("a transaction directory survived the commit: %s", path)
		}
	}
}

// TestStore_WritesJSONLikeUpstream pins the byte format: two-space indent, a
// trailing newline, and NO HTML escaping.
//
// The escaping is the subtle one. Go's encoder turns < into \u003c by default and
// JavaScript's JSON.stringify does not, so a summary containing "a < b" would
// produce a diff on a line nobody edited — in a directory whose purpose is a
// reviewable git history.
func TestStore_WritesJSONLikeUpstream(t *testing.T) {
	bookDir := t.TempDir()
	store := NewStore(bookDir)

	snapshot := newSnapshot(t)
	snapshot.Manifest.LastAppliedChapter = 1
	snapshot.CurrentState = CurrentStateState{
		Chapter: 1,
		Facts: []CurrentStateFact{{
			Subject: "Alice", Predicate: "saw", Object: "a <b> & c",
			ValidFromChapter: 1, ValidUntilChapter: nil, SourceChapter: 1,
		}},
	}
	if err := store.Save(snapshot); err != nil {
		t.Fatalf("save: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(bookDir, CurrentStatePath))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	content := string(raw)

	if strings.Contains(content, `\u003c`) || strings.Contains(content, `\u0026`) {
		t.Errorf("the JSON must not HTML-escape; got:\n%s", content)
	}
	if !strings.Contains(content, "a <b> & c") {
		t.Errorf("the value must be stored literally; got:\n%s", content)
	}
	if !strings.HasPrefix(content, "{\n  \"chapter\"") {
		t.Errorf("expected two-space indentation like JSON.stringify; got:\n%s", content)
	}
	if !strings.HasSuffix(content, "\n") {
		t.Errorf("expected a trailing newline; got:\n%q", content)
	}
}

// TestStore_ACommitLeavesNoTemporaryFiles pins that a successful save is clean.
func TestStore_ACommitLeavesNoTemporaryFiles(t *testing.T) {
	bookDir := t.TempDir()
	store := NewStore(bookDir)

	for chapter := 1; chapter <= 3; chapter++ {
		snapshot := newSnapshot(t)
		snapshot.Manifest.LastAppliedChapter = chapter
		snapshot.CurrentState.Chapter = chapter
		if err := store.Save(snapshot); err != nil {
			t.Fatalf("save %d: %v", chapter, err)
		}
	}

	entries, err := os.ReadDir(filepath.Join(bookDir, "story", "state"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			t.Errorf("unexpected hidden entry after a commit: %s", entry.Name())
		}
	}
}

// TestStore_MissingStateIsDistinguishable pins ErrNoState: a fresh book can be
// initialised, while a book that HAD state and reads as empty is a corruption the
// caller must not paper over.
func TestStore_MissingStateIsDistinguishable(t *testing.T) {
	_, err := NewStore(t.TempDir()).Load()
	if err == nil {
		t.Fatal("loading a book with no state must fail")
	}
	if !isNoState(err) {
		t.Fatalf("expected ErrNoState, got %v", err)
	}
}

// TestStore_AnUnknownFieldIsRefused pins `.strict()` parity.
//
// A hand-edited truth file with a misspelled key is refused by InkOS. Accepting it
// here would drop the value on the next save — silently deleting what the author
// wrote — so the decoder refuses it too.
func TestStore_AnUnknownFieldIsRefused(t *testing.T) {
	bookDir := t.TempDir()
	store := NewStore(bookDir)
	if _, err := store.CreateInitial(LanguageEN, nil); err != nil {
		t.Fatalf("create: %v", err)
	}

	path := filepath.Join(bookDir, ManifestPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	mangled := strings.Replace(string(raw), `"schemaVersion"`, `"schemaVersionTypo"`, 1)
	if err := os.WriteFile(path, []byte(mangled), 0o640); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := store.Load(); err == nil {
		t.Fatal("a file with an unknown field must be refused")
	}
}

// TestStore_SnapshotsRestoreThePriorState pins the rollback path: the snapshot
// taken before a chapter's delta returns the world as it was before it.
func TestStore_SnapshotsRestoreThePriorState(t *testing.T) {
	bookDir := t.TempDir()
	store := NewStore(bookDir)

	initial, err := store.CreateInitial(LanguageEN, nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := store.SaveSnapshot(1, initial); err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	delta := emptyDelta(1)
	delta.FactOps.Upsert = []StateFactInput{{Subject: "Alice", Predicate: "trusts", Object: "Bob"}}
	afterOne, err := ApplyDelta(initial, delta, false)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if err := store.Save(afterOne); err != nil {
		t.Fatalf("save: %v", err)
	}

	restored, err := store.LoadAtChapter(1)
	if err != nil {
		t.Fatalf("load snapshot: %v", err)
	}
	if len(restored.CurrentState.Facts) != 0 {
		t.Errorf("the snapshot must predate chapter 1's facts, got %+v", restored.CurrentState.Facts)
	}
	if restored.Manifest.LastAppliedChapter != 0 {
		t.Errorf("the snapshot must say chapter 0, got %d", restored.Manifest.LastAppliedChapter)
	}
}

// TestStore_TheProjectionsAreDerivedFromTheJSON pins the truth rule at the file
// level: editing a projection by hand does not change what Load reports, and the
// next Save overwrites the edit from the JSON.
func TestStore_TheProjectionsAreDerivedFromTheJSON(t *testing.T) {
	bookDir := t.TempDir()
	store := NewStore(bookDir)

	snapshot := newSnapshot(t)
	snapshot.Manifest.LastAppliedChapter = 1
	snapshot.CurrentState = CurrentStateState{
		Chapter: 1,
		Facts: []CurrentStateFact{{
			Subject: "Alice", Predicate: "trusts", Object: "Bob",
			ValidFromChapter: 1, SourceChapter: 1,
		}},
	}
	if err := store.Save(snapshot); err != nil {
		t.Fatalf("save: %v", err)
	}

	// An author edits the Markdown by hand.
	projectionPath := filepath.Join(bookDir, CurrentStateProjection)
	if err := os.WriteFile(projectionPath, []byte("# hand edited\n\n| nobody |\n"), 0o640); err != nil {
		t.Fatalf("write: %v", err)
	}

	// The truth is unchanged, because the projection is not truth.
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(loaded.CurrentState.Facts) != 1 {
		t.Fatalf("the hand-edited projection must not affect the JSON, got %+v", loaded.CurrentState)
	}

	// And a save rebuilds the projection from the JSON.
	if err := store.Save(loaded); err != nil {
		t.Fatalf("save: %v", err)
	}
	rebuilt, err := os.ReadFile(projectionPath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(rebuilt), "hand edited") {
		t.Errorf("the projection must be rebuilt from the JSON; got:\n%s", rebuilt)
	}
	if !strings.Contains(string(rebuilt), "Bob") {
		t.Errorf("the rebuilt projection must show the fact; got:\n%s", rebuilt)
	}
}

// isNoState reports whether err wraps ErrNoState.
func isNoState(err error) bool {
	return err != nil && errors.Is(err, ErrNoState)
}
