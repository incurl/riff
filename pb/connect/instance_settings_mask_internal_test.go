package connect

import (
	"context"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// saveSetting stores an instance_settings row for a test.
func saveSetting(t *testing.T, app core.App, key, payload string) {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("instance_settings")
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("key", key)
	record.Set("payload", payload)
	require.NoError(t, app.Save(record))
}

// TestGetInstanceSetting_TheSecretsAreNotReturned is the leak test.
//
// The proto marks the secret fields INPUT_ONLY and says the API key "is never
// returned by GetInstanceSetting". It WAS returned:
//
//	{"providers":[{"api_key":"sk-SECRET-KEY"}]}
//
// so a read handed the instance's API key to whoever asked.
func TestGetInstanceSetting_TheSecretsAreNotReturned(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)

	saveSetting(t, app, "AI", `{"providers":[{"id":"openai","type":"OPENAI","api_key":"sk-SECRET-KEY","endpoint":"https://api.openai.com/v1"}]}`)

	got, err := inst.GetInstanceSetting(withViewer(context.Background(), nil), &v1.GetInstanceSettingRequest{
		Name: "instance/settings/AI",
	})
	require.NoError(t, err)

	providers := got.GetAiSetting().GetProviders()
	require.Len(t, providers, 1)
	assert.Empty(t, providers[0].GetApiKey(), "the API key must not be returned")
	assert.True(t, providers[0].GetApiKeySet(), "the client must be told a key IS stored")
}

// TestBatchGetInstanceSettings_TheSecretsAreNotReturned pins the batch path.
//
// The batch is what the SPA calls on boot, so a leak here is a leak on every page
// load.
func TestBatchGetInstanceSettings_TheSecretsAreNotReturned(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)

	saveSetting(t, app, "AI", `{"providers":[{"id":"openai","type":"OPENAI","api_key":"sk-SECRET-KEY"}]}`)
	saveSetting(t, app, "STORAGE", `{"s3_config":{"access_key_id":"AKIA","access_key_secret":"s3-SECRET"}}`)
	saveSetting(t, app, "NOTIFICATION", `{"email":{"smtp_host":"mail.example.com","smtp_password":"smtp-SECRET"}}`)

	batch, err := inst.BatchGetInstanceSettings(withViewer(context.Background(), nil), &v1.BatchGetInstanceSettingsRequest{
		Names: []string{"instance/settings/AI", "instance/settings/STORAGE", "instance/settings/NOTIFICATION"},
	})
	require.NoError(t, err)
	require.Len(t, batch.GetSettings(), 3)

	for _, setting := range batch.GetSettings() {
		switch value := setting.GetValue().(type) {
		case *v1.InstanceSetting_AiSetting:
			for _, provider := range value.AiSetting.GetProviders() {
				assert.Empty(t, provider.GetApiKey(), "the API key must not be returned")
				assert.True(t, provider.GetApiKeySet())
			}
		case *v1.InstanceSetting_StorageSetting_:
			assert.Empty(t, value.StorageSetting.GetS3Config().GetAccessKeySecret(),
				"the S3 secret must not be returned")
			assert.True(t, value.StorageSetting.GetS3Config().GetAccessKeySecretSet())
		case *v1.InstanceSetting_NotificationSetting_:
			assert.Empty(t, value.NotificationSetting.GetEmail().GetSmtpPassword(),
				"the SMTP password must not be returned")
			assert.True(t, value.NotificationSetting.GetEmail().GetSmtpPasswordSet())
		default:
			// A setting with no secret in it.
		}
	}
}

// TestUpdateInstanceSetting_TheResponseCarriesTheRequestValue pins the WRITE path.
//
// The write must NOT be masked: an administrator saving a new secret is answered
// with what they saved, and masking the answer would look like the save failed.
func TestUpdateInstanceSetting_TheResponseCarriesTheRequestValue(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)

	admin := newSuperuser(t, app, "admin@example.com")

	written, err := inst.UpdateInstanceSetting(withViewer(context.Background(), admin), &v1.UpdateInstanceSettingRequest{
		Setting: &v1.InstanceSetting{
			Name: "instance/settings/AI",
			Value: &v1.InstanceSetting_AiSetting{
				AiSetting: &v1.InstanceSetting_AISetting{
					Providers: []*v1.InstanceSetting_AIProviderConfig{
						{Id: "openai", Type: v1.InstanceSetting_OPENAI, ApiKey: "sk-NEW-KEY"},
					},
				},
			},
		},
	})
	require.NoError(t, err)

	providers := written.GetAiSetting().GetProviders()
	require.Len(t, providers, 1)
	assert.Equal(t, "sk-NEW-KEY", providers[0].GetApiKey(),
		"the write path must answer with the value that was written")
}

// TestUpdateInstanceSetting_TheStoredPayloadKeepsTheSecret pins the trap.
//
// The proto's secret is INPUT_ONLY, so a client that READ the setting and then SAVED
// it back sends an EMPTY secret — because the read masked it. If the stored payload
// is written from the request verbatim, that empty string CLEARS the stored
// credential, and the next write to the bucket fails with an auth error the operator
// never sees.
//
// PocketBase's own S3 config survives (applyStorageSetting keeps the stored secret),
// so the instance looks configured while the row that holds the credential is empty.
// The row is the source of truth for the next boot, so it must keep the secret.
func TestUpdateInstanceSetting_TheStoredPayloadKeepsTheSecret(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)

	admin := newSuperuser(t, app, "admin@example.com")

	// The stored setting, with a secret in it.
	saveSetting(t, app, "STORAGE", `{"s3_config":{"access_key_id":"AKIA","access_key_secret":"s3-SECRET","endpoint":"https://s3.example.com","region":"auto","bucket":"files"}}`)

	// A client that READ the setting (so its secret is masked to "") and saves it back.
	_, err := inst.UpdateInstanceSetting(withViewer(context.Background(), admin), &v1.UpdateInstanceSettingRequest{
		Setting: &v1.InstanceSetting{
			Name: "instance/settings/STORAGE",
			Value: &v1.InstanceSetting_StorageSetting_{
				StorageSetting: &v1.InstanceSetting_StorageSetting{
					UploadSizeLimitMb: 100,
					FilepathTemplate:  "files/{filename}",
					S3Config: &v1.InstanceSetting_StorageSetting_S3Config{
						AccessKeyId:     "AKIA",
						AccessKeySecret: "", // the masked value, sent back
						Endpoint:        "https://s3.example.com",
						Region:          "auto",
						Bucket:          "files",
					},
				},
			},
		},
	})
	require.NoError(t, err)

	// The ROW must still hold the secret.
	row, err := app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": "STORAGE"})
	require.NoError(t, err)
	assert.Contains(t, row.GetString("payload"), "s3-SECRET",
		"the stored payload must keep the secret the client never saw")
}

// TestUpdateInstanceSetting_TheStoredAIKeyKeepsTheSecret pins the same trap for the
// AI providers.
//
// The providers are matched by their ID, which is what identifies a provider across
// a read and a save. A provider with no ID cannot be matched, and its key is not
// preserved — which is why the frontend keys them by ID.
func TestUpdateInstanceSetting_TheStoredAIKeyKeepsTheSecret(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)

	admin := newSuperuser(t, app, "admin@example.com")

	saveSetting(t, app, "AI", `{"providers":[{"id":"openai","type":"OPENAI","api_key":"sk-SECRET-KEY"}]}`)

	// The client read the setting (so its key is masked to "") and saves it back.
	_, err := inst.UpdateInstanceSetting(withViewer(context.Background(), admin), &v1.UpdateInstanceSettingRequest{
		Setting: &v1.InstanceSetting{
			Name: "instance/settings/AI",
			Value: &v1.InstanceSetting_AiSetting{
				AiSetting: &v1.InstanceSetting_AISetting{
					Providers: []*v1.InstanceSetting_AIProviderConfig{
						{Id: "openai", Type: v1.InstanceSetting_OPENAI, ApiKey: ""},
					},
				},
			},
		},
	})
	require.NoError(t, err)

	row, err := app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": "AI"})
	require.NoError(t, err)
	assert.Contains(t, row.GetString("payload"), "sk-SECRET-KEY",
		"the stored payload must keep the API key the client never saw")
}
