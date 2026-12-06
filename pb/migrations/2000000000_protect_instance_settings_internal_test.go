package migrations

import (
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// instanceSettingsRules reads the collection's rules off the live schema.
func instanceSettingsRules(t *testing.T, app core.App) (list, view string, createNil bool) {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("instance_settings")
	require.NoError(t, err)

	if collection.ListRule != nil {
		list = *collection.ListRule
	}
	if collection.ViewRule != nil {
		view = *collection.ViewRule
	}

	return list, view, collection.CreateRule == nil
}

// TestProtectInstanceSettings_AFreshInstallIsProtected pins the CREATE migration,
// which is the path a new instance takes.
//
// The collection shipped with PUBLIC rules, so an anonymous caller could read every
// instance setting payload — the AI api_key, the S3 secret, the SMTP password and
// the download signing key — through PocketBase's own record CRUD API.
func TestProtectInstanceSettings_AFreshInstallIsProtected(t *testing.T) {
	app := newTestApp(t)

	list, view, createNil := instanceSettingsRules(t, app)

	assert.Equal(t, "@request.auth.isSuperuser = true", list, "the list rule must not be public")
	assert.Equal(t, "@request.auth.isSuperuser = true", view, "the view rule must not be public")
	assert.True(t, createNil, "the create rule must stay server-only")
}

// TestProtectInstanceSettings_AnExistingInstanceIsUpgraded pins the SEPARATE
// migration, and it is the one that matters.
//
// A recorded migration never runs again, so editing the create migration would fix
// new installs only — every instance that already existed would keep the public
// rules and keep leaking its secrets, and nothing would say so. This simulates that
// instance: put the rules back to public, run the step, and require them to be
// closed.
func TestProtectInstanceSettings_AnExistingInstanceIsUpgraded(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("instance_settings")
	require.NoError(t, err)

	// The state an instance upgraded from the leaky version is in.
	public := ""
	collection.ListRule = &public
	collection.ViewRule = &public
	require.NoError(t, app.Save(collection))

	// Run the step.
	require.NoError(t, runProtectInstanceSettings(app))

	list, view, createNil := instanceSettingsRules(t, app)
	assert.Equal(t, "@request.auth.isSuperuser = true", list)
	assert.Equal(t, "@request.auth.isSuperuser = true", view)
	assert.True(t, createNil)
}

// TestProtectInstanceSettings_TheStepIsIdempotent pins idempotency.
//
// A migration that runs on every boot must be a no-op the second time, and it must
// not fail on an instance whose rules are already correct.
func TestProtectInstanceSettings_TheStepIsIdempotent(t *testing.T) {
	app := newTestApp(t)

	for range 2 {
		require.NoError(t, runProtectInstanceSettings(app))
	}

	list, view, _ := instanceSettingsRules(t, app)
	assert.Equal(t, "@request.auth.isSuperuser = true", list)
	assert.Equal(t, "@request.auth.isSuperuser = true", view)
}
