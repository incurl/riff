package migrations

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/dbutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCreateInkOSSettings_AFreshInstallHasIt pins the create migration.
func TestCreateInkOSSettings_AFreshInstallHasIt(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("inkos_settings")
	require.NoError(t, err)
	require.NotNil(t, collection)

	assert.Nil(t, collection.ListRule, "the list rule must be server-only")
	assert.Nil(t, collection.ViewRule, "the view rule must be server-only")
	assert.Nil(t, collection.CreateRule, "the create rule must be server-only")
	assert.Nil(t, collection.UpdateRule, "the update rule must be server-only")
	assert.Nil(t, collection.DeleteRule, "the delete rule must be server-only")
}

// TestCreateInkOSSettings_TheKeyIndexIsUnique pins the one-row-per-key guarantee.
//
// Without it the second write to a key is a SECOND row, and which one wins is
// decided by the database's row order rather than by the operator's last save.
func TestCreateInkOSSettings_TheKeyIndexIsUnique(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("inkos_settings")
	require.NoError(t, err)

	// The indexes are raw SQL statements, parsed the way PocketBase parses them.
	found := false
	for _, raw := range collection.Indexes {
		parsed := dbutils.ParseIndex(raw)
		if parsed.IndexName != "idx_inkos_settings_key" {
			continue
		}

		found = true
		assert.True(t, parsed.Unique, "the key index must be unique")
		assert.Equal(t, "key", parsed.Columns[0].Name)
	}
	assert.True(t, found, "the key index must exist")
}

// TestCreateInkOSSettings_IsIdempotent pins that a re-run is harmless.
func TestCreateInkOSSettings_IsIdempotent(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, runCreateInkOSSettings(app))
	require.NoError(t, runCreateInkOSSettings(app))

	_, err := app.FindCollectionByNameOrId("inkos_settings")
	require.NoError(t, err)
}

// TestCreateInkOSSettings_ThePayloadIsJSON pins the column the settings are stored
// in: a JSON field, not a text field an operator could corrupt by half-quoting.
func TestCreateInkOSSettings_ThePayloadIsJSON(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("inkos_settings")
	require.NoError(t, err)

	field := collection.Fields.GetByName("payload")
	require.NotNil(t, field, "the payload field must exist")
	assert.IsType(t, &core.JSONField{}, field, "the payload must be a JSON field")
}
