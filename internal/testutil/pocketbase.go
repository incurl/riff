package testutil

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

// DisableLogPersistence stops app from queueing log records for the
// data directory, so a test's t.TempDir() teardown cannot race
// PocketBase's own log batch writer.
//
// PocketBase's `initLogger` runs a 3-second ticker that flushes the
// accumulated log batch into `logs.db` (inside the data dir) from a
// `routine.FireAndForget` goroutine. That write is not joined by
// `ClearBootstrap`; the teardown hook only flushes the batches that
// are already queued. A tick that fires in the window between the
// test body returning and `ClearBootstrap` therefore keeps writing
// while the test framework is removing the temp dir. Observed
// symptoms, both intermittent and both landing on whichever test
// happens to be running:
//
//   - `TempDir RemoveAll cleanup: directory not empty`
//   - under `-race`, a DATA RACE between `ClearBootstrap` nil-ing
//     the DB handles and `initLogger`'s `AuxRunInTransaction` →
//     `createTxApp` reading them
//
// Setting `Logs.MaxDays = 0` shuts the writer off at the source:
// `BeforeAddFunc` returns false for every record, so nothing is
// ever queued and `BatchHandler.WriteAll` short-circuits with an
// empty batch before it can call `WriteFunc`. `runLogsWrite` has
// the same guard, so an already-in-flight tick also becomes a
// no-op.
//
// Call this immediately after `app.Bootstrap()` (the settings are
// loaded from the DB during bootstrap, so a mutation made before it
// is discarded). No test in this repo asserts on persisted logs, so
// the only behaviour change is that `logs.db` stays empty.
func DisableLogPersistence(app core.App) {
	if app == nil || app.Settings() == nil {
		return
	}
	app.Settings().Logs.MaxDays = 0
}

// CloseApp tears an app down the way a test needs it torn down.
//
// # WHY THIS EXISTS, WHEN ClearBootstrap ALREADY EXISTS
//
// `app.ClearBootstrap()` closes the database handles, but SQLite's close is a
// WRITE: it checkpoints the WAL and removes the `-wal` and `-shm` sidecars. So
// the teardown and the temp directory's removal are two writes to the same
// directory, and the test framework's `t.TempDir()` cleanup does not wait for
// the first one.
//
// The symptom is `TempDir RemoveAll cleanup: directory not empty`, and it is
// INTERMITTENT and lands on WHICHEVER TEST happened to be running — because
// whether the two writes collide depends on how loaded the machine is. That is
// the signature of a race, not of a broken test.
//
// This helper closes the app AND waits for the database files to settle before
// the directory is removed. The wait is what a plain `ClearBootstrap` lacks.
//
// The cleanup is registered with `t.Cleanup`, so it runs BEFORE `t.TempDir()`'s
// own removal: `t.TempDir` registers its cleanup when it is called, and
// cleanups run last-in-first-out, so a cleanup registered afterwards runs
// first.
func CloseApp(t *testing.T, app core.App) {
	t.Helper()

	t.Cleanup(func() {
		if app != nil {
			_ = app.ClearBootstrap()
		}

		waitForDataDirToSettle(app)
	})
}

// waitForDataDirToSettle waits for the data directory's files to stop changing.
//
// SQLite's close writes the WAL checkpoint and removes the sidecar files, so a
// removal that starts while that is happening finds the directory still
// changing underneath it. Waiting for the file set to be stable — twice in a
// row — is what makes the removal deterministic.
//
// The wait is bounded: a test that hangs is worse than a test that flakes, and
// the directory normally settles in microseconds.
func waitForDataDirToSettle(app core.App) {
	if app == nil {
		return
	}

	directory := app.DataDir()
	if directory == "" {
		return
	}

	const attempts = 40
	const interval = 25 * time.Millisecond

	previous := snapshotDataDir(directory)

	for attempt := 0; attempt < attempts; attempt++ {
		time.Sleep(interval)

		current := snapshotDataDir(directory)
		if current == previous {
			return
		}

		previous = current
	}
}

// snapshotDataDir lists the data directory's files and their sizes.
//
// The sizes are part of the snapshot because a file can keep the same NAME while
// its size changes — which is exactly what a WAL checkpoint does.
func snapshotDataDir(directory string) string {
	var builder strings.Builder

	_ = filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			// A file that cannot be read is a file whose size is unknown, which
			// is enough: the snapshot is compared for CHANGE, not for content.
			return nil //nolint:nilerr // an unreadable file is still a file
		}

		if entry.IsDir() {
			return nil
		}

		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil //nolint:nilerr // an unreadable file is still a file
		}

		relative, relErr := filepath.Rel(directory, path)
		if relErr != nil {
			relative = path
		}

		builder.WriteString(relative)
		builder.WriteString(":")
		builder.WriteString(strconv.FormatInt(info.Size(), 10))
		builder.WriteString("\n")

		return nil
	})

	return builder.String()
}
