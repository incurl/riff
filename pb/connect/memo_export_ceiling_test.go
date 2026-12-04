package connect

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// # WHY THESE TESTS EXIST
//
// `ExportMemos` builds a ZIP in memory and returns it as a single
// `google.api.HttpBody`, so its peak allocation is the archive's whole
// size plus the copy the response makes. The comment that used to
// describe it claimed a 256 MiB cap — and NOTHING enforced it, so a user
// with large attachments could allocate the whole 256 MB cgroup from
// their own data, with no privilege and no malformed input.
//
// A ceiling that is not tested is a comment. These pin it.

// TestTheCappedWriterRefusesToCrossTheCeiling pins that the ceiling
// stops the write rather than truncating it, so the caller can abandon
// the export cleanly instead of emitting a corrupt archive.
func TestTheCappedWriterRefusesToCrossTheCeiling(t *testing.T) {
	var sink bytes.Buffer
	w := &cappedWriter{w: &sink, limit: 10}

	n, err := w.Write([]byte("0123456789"))
	require.NoError(t, err, "a write exactly at the ceiling must succeed")
	assert.Equal(t, 10, n)

	_, err = w.Write([]byte("x"))
	require.Error(t, err, "a write past the ceiling must fail")
	assert.True(t, errors.Is(err, errExportTooLarge),
		"the failure must be the sentinel so the handler can answer ResourceExhausted")
	assert.Equal(t, 10, sink.Len(), "nothing past the ceiling may be written")
}

// TestTheCappedWriterAccumulatesAcrossWrites pins that the ceiling is
// on the TOTAL, not on any single write — a ZIP writer emits many small
// writes, so a per-write check would never fire.
func TestTheCappedWriterAccumulatesAcrossWrites(t *testing.T) {
	var sink bytes.Buffer
	w := &cappedWriter{w: &sink, limit: 10}

	for range 5 {
		_, err := w.Write([]byte("ab"))
		require.NoError(t, err)
	}

	_, err := w.Write([]byte("ab"))
	require.Error(t, err, "the ceiling must apply to the accumulated total")
	assert.True(t, errors.Is(err, errExportTooLarge))
}

// TestTheExportCeilingIsBoundedForASmallMachine pins the bug this
// ceiling was written against: it was originally tied to the IMPORT cap
// (256 MiB), which is exactly the machine's whole 256 MB cgroup — so a
// single export could still allocate everything and get the process
// OOM-killed. An in-memory ceiling has to leave room for the response
// copy and the rest of the process.
func TestTheExportCeilingIsBoundedForASmallMachine(t *testing.T) {
	const machineMemory = 256 * 1024 * 1024
	assert.Less(t, exportMaxArchiveBytes, int64(machineMemory)/2,
		"an in-memory archive ceiling must leave room for the response copy "+
			"and the rest of the process, not consume the whole cgroup")
}

// TestTheExportCeilingIsSmallerThanTheImportCeiling pins WHY the two
// differ, because they look like they should match:
//
//   - an import streams to a staging FILE, so its ceiling is a DISK one;
//   - an export builds the archive in RAM, so its ceiling is a MEMORY one.
//
// Making them equal is the bug above.
func TestTheExportCeilingIsSmallerThanTheImportCeiling(t *testing.T) {
	assert.Less(t, exportMaxArchiveBytes, importMaxTotalSize,
		"the in-memory export ceiling must be below the on-disk import ceiling")
}

// TestAnExportedArchiveIsAlwaysImportable pins the direction that DOES
// have to hold: anything the export can produce, the import accepts.
func TestAnExportedArchiveIsAlwaysImportable(t *testing.T) {
	assert.LessOrEqual(t, exportMaxArchiveBytes, importMaxTotalSize,
		"an archive the export produced must always be importable")
}
