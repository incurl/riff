package connect

import (
	"github.com/incurl/riff/pb/storage"
	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// applyStorageSetting writes the instance's storage setting to PocketBase's
// own S3 configuration.
//
// The setting is applied where it is saved, exactly as the mail setting is
// applied to `app.Settings().SMTP`: PocketBase's filesystem reads
// `app.Settings().S3`, so the files land in the bucket by themselves.
//
// **THE SECRET IS THE STORED ONE, NOT THE REQUEST'S.** The proto marks
// `access_key_secret` INPUT_ONLY, so it is accepted on a write and never
// returned on a read — and the STORED PAYLOAD is the only place it exists.
//
// That creates a trap: a save that omitted the secret would clear the
// stored one, and the next write to the bucket would fail with an auth
// error the operator never sees. So a request that carries no secret KEEPS
// the stored one — the same rule the SMTP password follows.
func (s *InstanceServer) applyStorageSetting(setting *v1.InstanceSetting_StorageSetting) error {
	if setting == nil {
		return nil
	}

	config, err := storage.FromInstanceSetting(setting)
	if err != nil {
		return err
	}

	// The stored secret, when the request carried none.
	if config.S3 != nil && config.S3.Secret == "" {
		stored, err := s.storedStorageSecret()
		if err != nil {
			return err
		}
		config.S3.Secret = stored
	}

	return storage.Apply(s.app, config)
}

// storedStorageSecret returns the S3 secret the stored payload holds.
//
// It is empty when there is no stored setting, when the setting stores
// locally, or when the payload cannot be read — and an unreadable payload
// must not fail the save: the setting is still saved, and the operator can
// correct the configuration.
func (s *InstanceServer) storedStorageSecret() (string, error) {
	row, err := s.app.FindFirstRecordByFilter("instance_settings", "key={:k}",
		map[string]any{"k": storage.SettingKey})
	if err != nil {
		// No stored setting: there is no secret to keep.
		return "", nil //nolint:nilerr // an absent setting keeps no secret
	}

	config, err := storage.FromStoredPayload(row.GetString("payload"))
	if err != nil {
		return "", nil //nolint:nilerr // an unreadable payload keeps no secret
	}
	if config.S3 == nil {
		return "", nil
	}

	return config.S3.Secret, nil
}
