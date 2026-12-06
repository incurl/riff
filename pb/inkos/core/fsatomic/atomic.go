// Package fsatomic commits a SET of files as one transaction, so a book's state
// is never half-written.
//
// It is a faithful port of InkOS's `packages/core/src/utils/atomic-file-set.ts`,
// and the protocol is the interesting part:
//
//  1. Every new file is written and fsynced into a staging directory inside the
//     root, so a crash leaves the real files untouched.
//  2. A journal naming every path and whether it already existed is written and
//     fsynced, then the phase flips to "prepared".
//  3. Existing targets are MOVED into a backup directory, then staged files are
//     RENAMED into place. Both are renames, so each file is atomic and a reader
//     never sees a partial one.
//  4. The journal flips to "committed" and the transaction directory is removed.
//
// A crash between 2 and 4 leaves a transaction directory behind. Recover rolls it
// back from the backups (phase "prepared") or discards it (phase "committed"), and
// it will not touch a transaction whose owning process is still alive.
//
// # Why not just rename each file
//
// Because the state is FOUR files that must agree: a manifest saying chapter 7
// beside a current_state still saying 6 is a corrupt book. Per-file renames make
// each file atomic and the SET inconsistent. This makes the set atomic.
package fsatomic

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	pkgerrors "github.com/pkg/errors"
)

// transactionPrefix marks a transaction directory inside the root.
const transactionPrefix = ".inkos-file-txn-"

// journalVersion is the only journal format this port writes or reads.
const journalVersion = 1

// ErrPathOverlap is the code upstream attaches when a set names both a directory
// and a path inside it.
var ErrPathOverlap = errors.New("ATOMIC_PATH_OVERLAP")

// Write is one file to stage.
type Write struct {
	// Path is relative to the transaction root.
	Path string
	Data []byte
}

// journal is the on-disk recovery record.
type journal struct {
	Version int            `json:"version"`
	PID     int            `json:"pid"`
	Phase   string         `json:"phase"`
	Entries []journalEntry `json:"entries"`
}

// journalEntry records one touched path and whether it existed before.
type journalEntry struct {
	Path    string `json:"path"`
	Existed bool   `json:"existed"`
}

// The two journal phases.
const (
	phasePrepared  = "prepared"
	phaseCommitted = "committed"
)

// rootLocks serialises commits per root, which is what stops two writers
// interleaving their renames.
var rootLocks sync.Map

// lockFor returns the mutex for one root.
func lockFor(root string) *sync.Mutex {
	absolute, err := filepath.Abs(root)
	if err != nil {
		absolute = root
	}
	value, _ := rootLocks.LoadOrStore(absolute, &sync.Mutex{})
	mutex, ok := value.(*sync.Mutex)
	if !ok {
		// The map only ever stores *sync.Mutex, so this is unreachable; a panic is
		// still better than silently returning a nil lock.
		panic("inkos/fsatomic: the root lock has an unexpected type")
	}
	return mutex
}

// Commit writes the set atomically and deletes the named paths in the same
// transaction.
//
// The deletes matter for parity: a chapter rollback removes files as well as
// writing them, and doing that outside the transaction would leave the removal
// un-rollback-able.
func Commit(root string, writes []Write, deletes []string) error {
	mutex := lockFor(root)
	mutex.Lock()
	defer mutex.Unlock()

	// A previous crash may have left a transaction behind; finish it before
	// writing anything new, or its backups would be overwritten.
	if _, err := recoverRoot(root); err != nil {
		return err
	}

	return commitLocked(root, writes, deletes)
}

// safeRelativePath refuses anything that could escape the root.
func safeRelativePath(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", pkgerrors.Errorf("inkos/fsatomic: empty path")
	}
	if filepath.IsAbs(trimmed) {
		return "", pkgerrors.Errorf("inkos/fsatomic: path must stay inside the root: %q", path)
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", pkgerrors.Errorf("inkos/fsatomic: path must stay inside the root: %q", path)
	}
	return cleaned, nil
}

// overlappingPaths reports the first path that is a parent of another, since a
// set cannot rename a directory and a file inside it in one pass.
func overlappingPaths(paths []string) string {
	for _, path := range paths {
		for _, other := range paths {
			if other == path {
				continue
			}
			if strings.HasPrefix(other, path+string(filepath.Separator)) {
				return path
			}
		}
	}
	return ""
}

// commit is the transaction body, run under the root lock.
func commitLocked(root string, writes []Write, deletes []string) error {
	// Normalise and validate every path FIRST: nothing is staged or moved until
	// the whole set is known to be legal.
	normalised := make([]Write, 0, len(writes))
	writePaths := make(map[string]struct{}, len(writes))
	for _, write := range writes {
		safe, err := safeRelativePath(write.Path)
		if err != nil {
			return err
		}
		if _, dup := writePaths[safe]; dup {
			return pkgerrors.Errorf("inkos/fsatomic: duplicate write path %q", safe)
		}
		writePaths[safe] = struct{}{}
		normalised = append(normalised, Write{Path: safe, Data: write.Data})
	}

	safeDeletes := make([]string, 0, len(deletes))
	for _, path := range deletes {
		safe, err := safeRelativePath(path)
		if err != nil {
			return err
		}
		if _, both := writePaths[safe]; both {
			return pkgerrors.Errorf("inkos/fsatomic: cannot write and delete %q", safe)
		}
		safeDeletes = append(safeDeletes, safe)
	}

	allPaths := make([]string, 0, len(writePaths)+len(safeDeletes))
	for path := range writePaths {
		allPaths = append(allPaths, path)
	}
	allPaths = append(allPaths, safeDeletes...)
	if conflict := overlappingPaths(allPaths); conflict != "" {
		return pkgerrors.Wrapf(ErrPathOverlap, "inkos/fsatomic: cannot touch both a directory and its children (%s)", conflict)
	}

	if err := os.MkdirAll(root, 0o750); err != nil {
		return pkgerrors.Wrap(err, "inkos/fsatomic: cannot create the root")
	}

	transactionDir, err := os.MkdirTemp(root, transactionPrefix+"*")
	if err != nil {
		return pkgerrors.Wrap(err, "inkos/fsatomic: cannot create the transaction directory")
	}

	stagedDir := filepath.Join(transactionDir, "staged")
	backupDir := filepath.Join(transactionDir, "backup")

	entries := make([]journalEntry, 0, len(allPaths))
	for _, path := range allPaths {
		_, statErr := os.Stat(filepath.Join(root, path))
		entries = append(entries, journalEntry{Path: path, Existed: statErr == nil})
	}
	record := journal{Version: journalVersion, PID: os.Getpid(), Phase: phasePrepared, Entries: entries}

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(transactionDir)
		}
	}()

	// 1. Stage every file, fsynced, so the bytes are durable before any rename.
	for _, write := range normalised {
		staged := filepath.Join(stagedDir, write.Path)
		if err := os.MkdirAll(filepath.Dir(staged), 0o750); err != nil {
			return pkgerrors.Wrapf(err, "inkos/fsatomic: cannot stage %q", write.Path)
		}
		if err := writeFileSynced(staged, write.Data); err != nil {
			return pkgerrors.Wrapf(err, "inkos/fsatomic: cannot stage %q", write.Path)
		}
	}

	// 2. Journal the intent. From here a crash is recoverable.
	if err := writeJournal(transactionDir, record); err != nil {
		return err
	}

	// 3. Move existing targets aside, then rename the staged files in.
	for _, path := range allPaths {
		target := filepath.Join(root, path)
		if _, statErr := os.Stat(target); statErr != nil {
			continue
		}
		backup := filepath.Join(backupDir, path)
		if err := os.MkdirAll(filepath.Dir(backup), 0o750); err != nil {
			return rollbackOrRetain(root, transactionDir, record, &cleanup,
				pkgerrors.Wrapf(err, "inkos/fsatomic: cannot back up %q", path))
		}
		if err := os.Rename(target, backup); err != nil {
			return rollbackOrRetain(root, transactionDir, record, &cleanup,
				pkgerrors.Wrapf(err, "inkos/fsatomic: cannot back up %q", path))
		}
	}

	for _, write := range normalised {
		target := filepath.Join(root, write.Path)
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return rollbackOrRetain(root, transactionDir, record, &cleanup,
				pkgerrors.Wrapf(err, "inkos/fsatomic: cannot create the directory for %q", write.Path))
		}
		if err := os.Rename(filepath.Join(stagedDir, write.Path), target); err != nil {
			return rollbackOrRetain(root, transactionDir, record, &cleanup,
				pkgerrors.Wrapf(err, "inkos/fsatomic: cannot commit %q", write.Path))
		}
	}

	// 4. Mark it committed: a transaction in this phase is discarded by recovery.
	record.Phase = phaseCommitted
	if err := writeJournal(transactionDir, record); err != nil {
		return rollbackOrRetain(root, transactionDir, record, &cleanup, err)
	}

	return nil
}

// rollbackOrRetain undoes a half-applied transaction, keeping the journal when it
// cannot. A journal that outlives the process is what a later Recover picks up.
func rollbackOrRetain(root, transactionDir string, record journal, cleanup *bool, cause error) error {
	if rollbackErr := rollback(root, transactionDir, record); rollbackErr != nil {
		*cleanup = false
		stalled := record
		stalled.PID = 0
		_ = writeJournal(transactionDir, stalled)
		return pkgerrors.Errorf("inkos/fsatomic: commit failed (%v) and rollback failed (%v); journal retained", cause, rollbackErr)
	}
	return cause
}

// rollback restores every touched path from the backups.
func rollback(root, transactionDir string, record journal) error {
	backupDir := filepath.Join(transactionDir, "backup")

	for _, entry := range record.Entries {
		target := filepath.Join(root, entry.Path)
		backup := filepath.Join(backupDir, entry.Path)

		if _, err := os.Stat(backup); err == nil {
			if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
				return err
			}
			// A file that was replaced is gone from the target, so the rename moves
			// the backup home. Backups are kept until the whole rollback returns, in
			// case recovery itself is interrupted and has to run again.
			if err := os.Rename(backup, target); err != nil {
				return err
			}
			continue
		}

		if !entry.Existed {
			// The path did not exist before the transaction, so a partial write must
			// not be left behind.
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}

	return nil
}

// Recover rolls back or discards abandoned transactions under root.
//
// It is called before every commit and once when a book is opened, which is what
// makes "the process died mid-write" a recoverable state rather than a corrupt
// book.
func Recover(root string) (int, error) {
	mutex := lockFor(root)
	mutex.Lock()
	defer mutex.Unlock()

	return recoverRoot(root)
}

// recoverRoot is recovery without taking the lock (the caller holds it).
func recoverRoot(root string) (int, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, pkgerrors.Wrap(err, "inkos/fsatomic: cannot scan the root")
	}

	recovered := 0
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), transactionPrefix) {
			continue
		}
		directory := filepath.Join(root, entry.Name())

		record, err := readJournal(directory)
		if err != nil {
			if os.IsNotExist(err) {
				// No journal: the transaction had not started replacing files. Left
				// for inspection rather than deleted, which is upstream's choice.
				continue
			}
			return recovered, err
		}

		if processAlive(record.PID) {
			// Another live process owns it; touching it would corrupt that write.
			continue
		}

		if record.Phase == phasePrepared {
			if err := rollback(root, directory, record); err != nil {
				return recovered, pkgerrors.Wrapf(err, "inkos/fsatomic: cannot roll back %q", entry.Name())
			}
		}

		if err := os.RemoveAll(directory); err != nil {
			return recovered, pkgerrors.Wrapf(err, "inkos/fsatomic: cannot remove %q", entry.Name())
		}
		recovered++
	}

	return recovered, nil
}

// readJournal loads a transaction's journal.
func readJournal(directory string) (journal, error) {
	data, err := os.ReadFile(filepath.Join(directory, "journal.json"))
	if err != nil {
		return journal{}, err
	}

	var record journal
	if err := json.Unmarshal(data, &record); err != nil {
		return journal{}, pkgerrors.Wrapf(err, "inkos/fsatomic: malformed journal in %q", directory)
	}
	if record.Version != journalVersion {
		return journal{}, pkgerrors.Errorf("inkos/fsatomic: unknown journal version %d in %q", record.Version, directory)
	}

	return record, nil
}

// writeJournal writes the journal atomically: a torn journal would be
// unreadable, and the journal is the only thing that makes recovery possible.
func writeJournal(transactionDir string, record journal) error {
	data, err := json.Marshal(record)
	if err != nil {
		return pkgerrors.Wrap(err, "inkos/fsatomic: cannot encode the journal")
	}

	temporary := filepath.Join(transactionDir, "journal.next")
	if err := writeFileSynced(temporary, data); err != nil {
		return pkgerrors.Wrap(err, "inkos/fsatomic: cannot write the journal")
	}
	if err := os.Rename(temporary, filepath.Join(transactionDir, "journal.json")); err != nil {
		return pkgerrors.Wrap(err, "inkos/fsatomic: cannot publish the journal")
	}

	return syncDir(transactionDir)
}

// writeFileSynced writes a file and fsyncs it before closing.
func writeFileSynced(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}

	return file.Close()
}

// syncDir fsyncs a directory so a rename inside it is durable. Best effort: some
// filesystems refuse it, and a failure there must not fail the commit.
func syncDir(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = directory.Close() }()

	_ = directory.Sync()
	return nil
}

// processAlive reports whether a journal's owner is still running.
//
// A live owner means the transaction is IN PROGRESS, not abandoned: recovering it
// would yank backups out from under a writer that is mid-commit. Signal 0 is the
// portable probe — it performs the permission and existence checks without
// delivering anything.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}

	err = process.Signal(syscall.Signal(0))
	switch {
	case err == nil:
		return true
	case errors.Is(err, os.ErrProcessDone):
		return false
	case errors.Is(err, syscall.ESRCH):
		return false
	default:
		// EPERM: the process exists but belongs to another user.
		return true
	}
}
