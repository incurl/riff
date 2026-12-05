package migrations

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// entryContentMax reads the bound off the live schema.
func entryContentMax(t *testing.T, app core.App) int {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("miniflux_entries")
	require.NoError(t, err)

	field, ok := collection.Fields.GetByName("content").(*core.TextField)
	require.True(t, ok, "content must still be a text field")
	return field.Max
}

// TestMinifluxEntryContentMax_AFreshInstallHasIt pins the create migration, which
// is the path a new instance takes.
func TestMinifluxEntryContentMax_AFreshInstallHasIt(t *testing.T) {
	app := newTestApp(t)

	assert.Equal(t, minifluxEntryContentMax, entryContentMax(t, app))
}

// TestMinifluxEntryContentMax_AnExistingInstanceIsUpgraded pins the SEPARATE
// migration, and it is the one that matters.
//
// A recorded migration never runs again, so editing the create migration would fix
// new installs only — every instance that already existed would keep the unbounded
// field, and nothing would say so. This simulates that instance: put the field back
// to unlimited, run the step, and require it to be bounded.
func TestMinifluxEntryContentMax_AnExistingInstanceIsUpgraded(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("miniflux_entries")
	require.NoError(t, err)

	field, ok := collection.Fields.GetByName("content").(*core.TextField)
	require.True(t, ok)

	// The state a pre-change instance is in.
	field.Max = 0
	require.NoError(t, app.Save(collection))
	require.Equal(t, 0, entryContentMax(t, app))

	// The upgrade.
	require.NoError(t, runSetMinifluxEntryContentMax(app))

	assert.Equal(t, minifluxEntryContentMax, entryContentMax(t, app))
}

// TestMinifluxEntryContentMax_IsIdempotent pins that a re-run is harmless.
func TestMinifluxEntryContentMax_IsIdempotent(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, runSetMinifluxEntryContentMax(app))
	require.NoError(t, runSetMinifluxEntryContentMax(app))

	assert.Equal(t, minifluxEntryContentMax, entryContentMax(t, app))
}

// TestMinifluxEntryContentMax_ThePortMayNotBeInstalled pins that the step is a
// no-op rather than an error on a database that never ran the create migration.
func TestMinifluxEntryContentMax_ThePortMayNotBeInstalled(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("miniflux_entries")
	require.NoError(t, err)
	require.NoError(t, app.Delete(collection))

	assert.NoError(t, runSetMinifluxEntryContentMax(app), "an absent collection is not a failure")
}
