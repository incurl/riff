package umbrella

import (
	"encoding/json"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"

	apiv1 "github.com/incurl/riff/proto/gen/api/v1"

	_ "github.com/incurl/riff/pb/migrations"
)

// TestComposeWith pins the pure rule, which the React SPA mirrors
// (`web/src/lib/module-title.ts`) — the two must produce the same string.
func TestComposeWith(t *testing.T) {
	tests := []struct {
		name     string
		umbrella string
		title    string
		want     string
	}{
		{name: "no umbrella", umbrella: "", title: "Forum", want: "Forum"},
		{name: "blank umbrella", umbrella: "   ", title: "Forum", want: "Forum"},
		{name: "umbrella", umbrella: "Acme", title: "Forum", want: "Acme::Forum"},
		{name: "umbrella with spaces", umbrella: " Acme ", title: " Forum ", want: "Acme::Forum"},
		{name: "already prefixed", umbrella: "Acme", title: "Acme::Forum", want: "Acme::Forum"},
		{name: "different prefix", umbrella: "Acme", title: "Other::Forum", want: "Acme::Other::Forum"},
		{name: "blank title", umbrella: "Acme", title: "", want: "Acme::"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, ComposeWith(test.umbrella, test.title))
		})
	}
}

// TestStripWith pins the write-side half: a form that shows the composed title
// must save the module's own name, or every visit adds a prefix.
func TestStripWith(t *testing.T) {
	assert.Equal(t, "Forum", StripWith("Acme", "Acme::Forum"))
	assert.Equal(t, "Acme Wiki", StripWith("Acme", "  Acme::Acme Wiki  "))
	assert.Equal(t, "Forum", StripWith("Acme", "Forum"), "an unprefixed value is unchanged")
	assert.Equal(t, "Acme::Forum", StripWith("", "Acme::Forum"), "no umbrella means nothing to strip")
	assert.Equal(t, "Other::Forum", StripWith("Acme", "Other::Forum"))
	assert.Equal(t, "", StripWith("Acme", "Acme::"))
}

// TestName_ReadsTheGeneralSetting pins where the value lives and that a broken
// or missing row is "no umbrella" rather than an error — three modules' titles
// must not fail because one settings row is unreadable.
func TestName_ReadsTheGeneralSetting(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	assert.Empty(t, Name(app), "a fresh instance has no umbrella")
	assert.Equal(t, "Forum", Compose(app, "Forum"))

	seedGeneralSetting(t, app, &apiv1.InstanceSetting_GeneralSetting{UmbrellaName: "  Acme  "})

	assert.Equal(t, "Acme", Name(app))
	assert.Equal(t, "Acme::Forum", Compose(app, "Forum"))
	assert.Equal(t, "Forum", Strip(app, "Acme::Forum"))

	// A payload that is not JSON is "no umbrella", not a panic.
	row, err := app.FindFirstRecordByFilter(settingsCollection, "key = {:key}", map[string]any{"key": generalKey})
	require.NoError(t, err)
	row.Set("payload", "{not json")
	require.NoError(t, app.Save(row))

	assert.Empty(t, Name(app))
	assert.Equal(t, "Forum", Compose(app, "Forum"))
}

// seedGeneralSetting writes the memos GENERAL instance setting.
func seedGeneralSetting(t *testing.T, app core.App, setting *apiv1.InstanceSetting_GeneralSetting) {
	t.Helper()

	payload, err := json.Marshal(setting)
	require.NoError(t, err)

	collection, err := app.FindCollectionByNameOrId(settingsCollection)
	require.NoError(t, err)

	record, err := app.FindFirstRecordByFilter(settingsCollection, "key = {:key}", map[string]any{"key": generalKey})
	if err != nil {
		record = core.NewRecord(collection)
		record.Set("key", generalKey)
	}
	record.Set("payload", string(payload))
	require.NoError(t, app.Save(record))
}
