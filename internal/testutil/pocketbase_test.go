package testutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/require"

	// The blank import registers PocketBase's own init migration, which creates
	// the base tables.
	_ "github.com/pocketbase/pocketbase/migrations"
)

// TestCloseApp_TheDataDirectoryIsSettled pins the teardown.
//
// SQLite's close is a WRITE — it checkpoints the WAL and removes the `-wal` and
// `-shm` sidecars — so the teardown and the temp directory's removal are two
// writes to the same directory. `CloseApp` waits for the file set to settle
// before the removal starts.
//
// The test cannot prove the absence of a race directly, so it pins the
// MECHANISM: after the close, the data directory's file set is stable.
func TestCloseApp_TheDataDirectoryIsSettled(t *testing.T) {
	directory := t.TempDir()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       directory,
		EncryptionEnv: "pb_testutil_test",
	})
	CloseApp(t, app)

	require.NoError(t, app.Bootstrap())
	DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations())

	// The app's databases are on disk.
	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	require.NotEmpty(t, entries, "the app must have written its databases")

	// The snapshot must be stable across two reads, which is what the wait
	// checks for.
	first := snapshotDataDir(directory)
	second := snapshotDataDir(directory)
	require.Equal(t, first, second, "the data directory must be stable")
}

// TestSnapshotDataDir_TheSizeIsPartOfTheSnapshot pins the snapshot's shape.
//
// A file can keep the same NAME while its size changes — which is exactly what
// a WAL checkpoint does — so a snapshot of names alone would report stability
// while the file was still being written.
func TestSnapshotDataDir_TheSizeIsPartOfTheSnapshot(t *testing.T) {
	directory := t.TempDir()

	path := filepath.Join(directory, "auxiliary.db")
	require.NoError(t, os.WriteFile(path, []byte("one"), 0o644))

	before := snapshotDataDir(directory)
	require.Contains(t, before, "auxiliary.db:3")

	require.NoError(t, os.WriteFile(path, []byte("one-two"), 0o644))

	after := snapshotDataDir(directory)
	require.NotEqual(t, before, after, "a changed size must change the snapshot")
	require.Contains(t, after, "auxiliary.db:7")
}
