package fsatomic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFile is a test helper that fails the test on error.
func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// readFile is a test helper that fails the test on error.
func readFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// TestCommit_WritesTheWholeSet pins the happy path.
func TestCommit_WritesTheWholeSet(t *testing.T) {
	root := t.TempDir()

	err := Commit(root, []Write{
		{Path: "story/state/manifest.json", Data: []byte("one")},
		{Path: "story/state/hooks.json", Data: []byte("two")},
	}, nil)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}

	if got := readFile(t, filepath.Join(root, "story/state/manifest.json")); got != "one" {
		t.Errorf("expected %q, got %q", "one", got)
	}
	if got := readFile(t, filepath.Join(root, "story/state/hooks.json")); got != "two" {
		t.Errorf("expected %q, got %q", "two", got)
	}
}

// TestRecover_RollsBackAnAbandonedTransaction pins the crash path.
//
// The transaction is reconstructed by hand exactly as it would look after a crash
// between "backups moved aside" and "staged files renamed in": the target holds the
// NEW content, the backup holds the OLD, and the journal says phase=prepared with a
// dead owner. Recovery must restore the old bytes, because a half-written book that
// keeps the new ones is a book the author cannot trust.
func TestRecover_RollsBackAnAbandonedTransaction(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "story/state/manifest.json")

	writeFile(t, target, "NEW — written by the crashed transaction")

	transactionDir := filepath.Join(root, transactionPrefix+"abc123")
	writeFile(t, filepath.Join(transactionDir, "backup/story/state/manifest.json"), "OLD")

	record := journal{
		Version: journalVersion,
		PID:     0, // no such process
		Phase:   phasePrepared,
		Entries: []journalEntry{{Path: "story/state/manifest.json", Existed: true}},
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	writeFile(t, filepath.Join(transactionDir, "journal.json"), string(payload))

	recovered, err := Recover(root)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovered != 1 {
		t.Errorf("expected one recovered transaction, got %d", recovered)
	}

	if got := readFile(t, target); got != "OLD" {
		t.Errorf("the rollback must restore the pre-transaction bytes, got %q", got)
	}
	if _, statErr := os.Stat(transactionDir); !os.IsNotExist(statErr) {
		t.Error("the abandoned transaction directory must be removed")
	}
}

// TestRecover_DiscardsACommittedTransaction pins that a transaction which reached
// "committed" is NOT rolled back: its new bytes are the truth.
func TestRecover_DiscardsACommittedTransaction(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "story/state/manifest.json")
	writeFile(t, target, "COMMITTED")

	transactionDir := filepath.Join(root, transactionPrefix+"committed")
	writeFile(t, filepath.Join(transactionDir, "backup/story/state/manifest.json"), "STALE BACKUP")

	record := journal{
		Version: journalVersion,
		PID:     0,
		Phase:   phaseCommitted,
		Entries: []journalEntry{{Path: "story/state/manifest.json", Existed: true}},
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	writeFile(t, filepath.Join(transactionDir, "journal.json"), string(payload))

	if _, err := Recover(root); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if got := readFile(t, target); got != "COMMITTED" {
		t.Errorf("a committed transaction must not be rolled back, got %q", got)
	}
}

// TestRecover_LeavesALiveTransactionAlone pins that recovery will not yank the
// backups out from under a writer that is still working.
func TestRecover_LeavesALiveTransactionAlone(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "story/state/manifest.json")
	writeFile(t, target, "IN PROGRESS")

	transactionDir := filepath.Join(root, transactionPrefix+"live")
	writeFile(t, filepath.Join(transactionDir, "backup/story/state/manifest.json"), "OLD")

	record := journal{
		Version: journalVersion,
		PID:     os.Getpid(), // this process is very much alive
		Phase:   phasePrepared,
		Entries: []journalEntry{{Path: "story/state/manifest.json", Existed: true}},
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	writeFile(t, filepath.Join(transactionDir, "journal.json"), string(payload))

	recovered, err := Recover(root)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if recovered != 0 {
		t.Errorf("a live transaction must not be recovered, got %d", recovered)
	}
	if got := readFile(t, target); got != "IN PROGRESS" {
		t.Errorf("a live transaction's target must be untouched, got %q", got)
	}
}

// TestCommit_RefusesAPathOutsideTheRoot pins the traversal guard: a book path is
// derived from a URL segment, so `../..` must never reach the filesystem.
func TestCommit_RefusesAPathOutsideTheRoot(t *testing.T) {
	root := t.TempDir()

	for _, path := range []string{"../escape", "/absolute", "   ", "story/../../escape"} {
		if err := Commit(root, []Write{{Path: path, Data: []byte("x")}}, nil); err == nil {
			t.Errorf("path %q must be refused", path)
		}
	}
}

// TestCommit_RefusesADirectoryAndItsChild pins the overlap guard: renaming a
// directory and a file inside it in one pass cannot be rolled back.
func TestCommit_RefusesADirectoryAndItsChild(t *testing.T) {
	root := t.TempDir()

	err := Commit(root, []Write{
		{Path: "story", Data: []byte("x")},
		{Path: "story/state.json", Data: []byte("y")},
	}, nil)
	if err == nil {
		t.Fatal("a set touching a directory and its child must be refused")
	}
	if !strings.Contains(err.Error(), ErrPathOverlap.Error()) {
		t.Errorf("expected the ATOMIC_PATH_OVERLAP code, got %v", err)
	}
}
