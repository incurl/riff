package storage

import (
	"context"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
	apiv1 "github.com/incurl/riff/proto/gen/api/v1"

	_ "github.com/incurl/riff/pb/migrations"
)

// The storage setting and PocketBase's S3 configuration.
//
// PocketBase's filesystem is S3-aware on its own: `app.NewFilesystem()`
// reads `app.Settings().S3`, and enabling it moves EVERY record file into
// the bucket — the attachments, the avatars, the forum's uploads, the wiki's
// branding. The instance's STORAGE setting is written to it where the
// setting is saved, and this package is the only place that writes it.
//
// The storage bridge it replaced uploaded the `attachments` by hand and
// recorded the URL in a `remote_url` column that NOTHING EVER READ — so the
// configured backend duplicated the bytes and changed nothing an operator
// could observe.

// newTestApp boots a PocketBase app with a temp data dir.
func newTestApp(t *testing.T) core.App {
	t.Helper()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "pb_storage_test",
	})
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	require.NoError(t, app.Bootstrap())
	testutil.DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations())

	return app
}

// TestApply_AnS3ConfigurationEnablesTheStore pins that a complete
// configuration turns PocketBase's own S3 store on.
//
// The store is the mechanism: with it enabled, `app.NewFilesystem()`
// returns an S3-backed filesystem and every record file lands in the
// bucket.
func TestApply_AnS3ConfigurationEnablesTheStore(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, Apply(app, Config{S3: &S3{
		Endpoint:       "https://s3.example.test",
		Region:         "us-east-1",
		Bucket:         "riff",
		AccessKey:      "key",
		Secret:         "secret",
		ForcePathStyle: true,
	}}))

	settings := app.Settings()
	assert.True(t, settings.S3.Enabled, "the store must be enabled")
	assert.Equal(t, "riff", settings.S3.Bucket)
	assert.Equal(t, "https://s3.example.test", settings.S3.Endpoint)
	assert.Equal(t, "key", settings.S3.AccessKey)
	assert.Equal(t, "secret", settings.S3.Secret)
	assert.True(t, settings.S3.ForcePathStyle)
}

// TestApply_AnIncompleteConfigurationDoesNotEnableTheStore pins that a
// half-configured bucket does not half-enable the store.
//
// An enabled store without a secret fails the FIRST WRITE with an error the
// operator never sees — the file surface answers 404 and the upload answers
// 500. So an incomplete configuration leaves the store off, and the
// instance keeps working on the local disk.
func TestApply_AnIncompleteConfigurationDoesNotEnableTheStore(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, Apply(app, Config{S3: &S3{
		Endpoint: "https://s3.example.test",
		Region:   "us-east-1",
		Bucket:   "riff",
		// No access key and no secret.
	}}))

	assert.False(t, app.Settings().S3.Enabled,
		"an incomplete configuration must not enable the store")
}

// TestApply_LocalDisablesTheStore pins that switching back to the local
// disk turns the store OFF.
//
// An operator who switches the storage setting back to LOCAL expects the
// files to stop going to the bucket. A configuration that only ever turns
// things ON would leave the store on — and the operator would keep paying
// for a bucket they turned off.
func TestApply_LocalDisablesTheStore(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, Apply(app, Config{S3: &S3{
		Endpoint:  "https://s3.example.test",
		Region:    "us-east-1",
		Bucket:    "riff",
		AccessKey: "key",
		Secret:    "secret",
	}}))
	require.True(t, app.Settings().S3.Enabled)

	require.NoError(t, Apply(app, Config{}))

	assert.False(t, app.Settings().S3.Enabled, "the local setting must disable the store")
	assert.Empty(t, app.Settings().S3.Bucket, "the bucket must be cleared")
}

// TestFromInstanceSetting_ReadsTheLegacyShape pins that the memos-shaped
// STORAGE setting is translated.
//
// The proto carries the legacy shape (`storage_type` + `s3_config`), and
// that is what the instance settings page writes.
func TestFromInstanceSetting_ReadsTheLegacyShape(t *testing.T) {
	config, err := FromInstanceSetting(&apiv1.InstanceSetting_StorageSetting{
		StorageType: apiv1.InstanceSetting_StorageSetting_S3,
		S3Config: &apiv1.InstanceSetting_StorageSetting_S3Config{
			Endpoint:        "https://s3.example.test",
			Region:          "auto",
			Bucket:          "riff",
			AccessKeyId:     "key",
			AccessKeySecret: "secret",
			UsePathStyle:    true,
		},
	})
	require.NoError(t, err)

	require.NotNil(t, config.S3)
	assert.Equal(t, "https://s3.example.test", config.S3.Endpoint)
	assert.Equal(t, "auto", config.S3.Region)
	assert.Equal(t, "riff", config.S3.Bucket)
	assert.Equal(t, "key", config.S3.AccessKey)
	assert.Equal(t, "secret", config.S3.Secret)
	assert.True(t, config.S3.ForcePathStyle)
}

// TestFromInstanceSetting_LocalStoresLocally pins that a local setting
// resolves to no S3 configuration at all.
func TestFromInstanceSetting_LocalStoresLocally(t *testing.T) {
	config, err := FromInstanceSetting(&apiv1.InstanceSetting_StorageSetting{
		StorageType: apiv1.InstanceSetting_StorageSetting_LOCAL,
	})
	require.NoError(t, err)

	assert.Nil(t, config.S3, "a local setting configures no bucket")
}

// TestFromInstanceSetting_S3WithoutAConfigIsAnError pins that an S3
// setting with no configuration is an ERROR rather than a silent fall back
// to the local disk.
//
// An operator who configured a bucket and got a local disk would believe
// their files are in the bucket. The refusal is the honest answer.
func TestFromInstanceSetting_S3WithoutAConfigIsAnError(t *testing.T) {
	_, err := FromInstanceSetting(&apiv1.InstanceSetting_StorageSetting{
		StorageType: apiv1.InstanceSetting_StorageSetting_S3,
	})

	assert.Error(t, err, "an S3 setting without a configuration must be refused")
}

// TestApplyStored_AFillsAnEmptyConfiguration pins the boot-time half.
//
// An instance whose PocketBase settings were reset — by an upgrade, by a
// restore of the PocketBase database, or by hand in the dashboard — would
// otherwise lose its bucket and silently fall back to the local disk.
func TestApplyStored_AFillsAnEmptyConfiguration(t *testing.T) {
	app := newTestApp(t)

	// The stored setting, with the secret the row holds.
	payload := `{"storageType":"S3","s3Config":{"endpoint":"https://s3.example.test","region":"auto","bucket":"riff","accessKeyId":"key","accessKeySecret":"secret"}}`
	storeSetting(t, app, payload)

	require.NoError(t, ApplyStored(context.Background(), app))

	assert.True(t, app.Settings().S3.Enabled, "the stored setting must enable the store")
	assert.Equal(t, "riff", app.Settings().S3.Bucket)
	assert.Equal(t, "secret", app.Settings().S3.Secret,
		"the stored secret must reach the S3 configuration")
}

// TestApplyStored_ALiveConfigurationIsAuthoritative pins that a live S3
// configuration is not overwritten.
//
// The values are visible in PocketBase's own dashboard, so an operator may
// have changed them there. The stored setting fills an EMPTY configuration;
// it does not fight a live one.
func TestApplyStored_ALiveConfigurationIsAuthoritative(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, Apply(app, Config{S3: &S3{
		Endpoint:  "https://live.example.test",
		Region:    "us-east-1",
		Bucket:    "live",
		AccessKey: "live-key",
		Secret:    "live-secret",
	}}))

	payload := `{"storageType":"S3","s3Config":{"endpoint":"https://stored.example.test","bucket":"stored","accessKeyId":"key","accessKeySecret":"secret"}}`
	storeSetting(t, app, payload)

	require.NoError(t, ApplyStored(context.Background(), app))

	assert.Equal(t, "live", app.Settings().S3.Bucket, "a live configuration must not be overwritten")
	assert.Equal(t, "live-secret", app.Settings().S3.Secret)
}

// TestApplyStored_ALocalSettingDoesNotEnableTheStore pins that a stored
// LOCAL setting leaves the store off.
func TestApplyStored_ALocalSettingDoesNotEnableTheStore(t *testing.T) {
	app := newTestApp(t)

	storeSetting(t, app, `{"storageType":"LOCAL"}`)

	require.NoError(t, ApplyStored(context.Background(), app))

	assert.False(t, app.Settings().S3.Enabled, "a local setting must not enable the store")
}

// TestApplyStored_NoStoredSettingIsALocalInstance pins that an instance
// with no stored setting is not an error.
func TestApplyStored_NoStoredSettingIsALocalInstance(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, ApplyStored(context.Background(), app))

	assert.False(t, app.Settings().S3.Enabled)
}

// storeSetting writes the STORAGE payload into the `instance_settings` row.
func storeSetting(t *testing.T, app core.App, payload string) {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("instance_settings")
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("key", SettingKey)
	record.Set("payload", payload)
	require.NoError(t, app.Save(record))
}
