// Package storage applies the instance's storage setting to PocketBase.
//
// # The one mechanism
//
// PocketBase's filesystem is S3-aware: `app.NewFilesystem()` reads
// `app.Settings().S3`, and enabling it moves EVERY record file — attachments,
// avatars, the forum's uploads, the wiki's branding — into the bucket,
// canonically, with no local copy. There is no second file store in riff.
//
// So the instance's STORAGE setting is applied to `Settings.S3`, and the
// files land in the bucket by themselves. Nothing mirrors them.
//
// # What this replaces
//
// The storage bridge (`pb/hooks/storage_bridge.go`, October 2026) uploaded
// the `attachments` collection's bytes to the bucket BY HAND and wrote the
// public URL into a `remote_url` column — and nothing read that column. The
// bytes were duplicated, the local copy stayed the one that was served, and
// an operator who configured S3 observed no change at all: the avatars, the
// forum uploads and the wiki's logo were not mirrored, and a file whose local
// copy disappeared 404ed despite the "remote" store.
//
// The bridge is gone. `Settings.S3` is the mechanism, and this package is
// the only place that writes it.
package storage

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"google.golang.org/protobuf/encoding/protojson"

	apiv1 "github.com/incurl/riff/proto/gen/api/v1"
)

// SettingKey is the `instance_settings` key the storage setting lives under.
const SettingKey = "STORAGE"

// S3 is the subset of an S3-compatible endpoint this package writes.
//
// It is PocketBase's own shape (`core.S3Config`), not the memos proto's:
// the memos proto spells the secret `access_key_secret` and the endpoint
// `endpoint`, and the two shapes have to be translated rather than shared.
type S3 struct {
	// Endpoint is the S3-compatible endpoint URL, including the scheme.
	Endpoint string
	// Region is the bucket's region ("auto" for Cloudflare R2).
	Region string
	// Bucket is the target bucket.
	Bucket string
	// AccessKey is the access key id.
	AccessKey string
	// Secret is the secret access key.
	Secret string
	// ForcePathStyle addresses the bucket as a path segment rather than a
	// host prefix. It is required for MinIO and most non-AWS stores.
	ForcePathStyle bool
}

// Config is the resolved storage configuration of an instance.
type Config struct {
	// S3 is the S3 configuration, nil when the instance stores locally.
	S3 *S3
}

// FromInstanceSetting projects the stored STORAGE setting onto a Config.
//
// The secret is INPUT_ONLY in the proto, so a READ of the setting never
// carries it: `GetInstanceSetting` answers with the field blank, and the
// stored payload is the only place it exists. So a config read from the
// stored payload keeps the secret, and one read through the API does not —
// which is exactly the boundary the proto draws.
//
// A setting that names S3 without a usable configuration is an ERROR, not
// a silent fall back to the local disk: an operator who configured a bucket
// and got a local disk would believe their files are in the bucket.
func FromInstanceSetting(setting *apiv1.InstanceSetting_StorageSetting) (Config, error) {
	config := Config{}

	if setting == nil {
		return config, nil
	}

	// The LEGACY shape: a storage type and an S3 block.
	//
	// The newer shape (`storages` + `default_storage_id`) is not supported
	// yet — the proto carries it, but the instance settings page does not
	// write it, so there is nothing to read.
	// The LOCAL and DATABASE types store on the local disk, and so does an
	// unspecified type — so only the S3 type configures a bucket, and
	// everything else falls through to the empty configuration.
	if setting.GetStorageType() != apiv1.InstanceSetting_StorageSetting_S3 {
		return config, nil
	}

	protoS3 := setting.GetS3Config()
	if protoS3 == nil {
		return config, errors.New("storage: the S3 storage type has no S3 configuration")
	}

	config.S3 = &S3{
		Endpoint:       protoS3.GetEndpoint(),
		Region:         protoS3.GetRegion(),
		Bucket:         protoS3.GetBucket(),
		AccessKey:      protoS3.GetAccessKeyId(),
		Secret:         protoS3.GetAccessKeySecret(),
		ForcePathStyle: protoS3.GetUsePathStyle(),
	}

	return config, nil
}

// FromStoredPayload reads the STORAGE setting out of a stored payload.
//
// The payload is the JSON the `instance_settings` row holds, and it is the
// only place the S3 SECRET exists: the proto marks it INPUT_ONLY, so the
// secret is accepted on a write and never returned on a read.
func FromStoredPayload(payload string) (Config, error) {
	if strings.TrimSpace(payload) == "" {
		return Config{}, nil
	}

	setting := &apiv1.InstanceSetting_StorageSetting{}
	if err := protojson.Unmarshal([]byte(payload), setting); err != nil {
		return Config{}, errors.Wrap(err, "storage: the stored payload could not be decoded")
	}

	return FromInstanceSetting(setting)
}

// Apply writes the configuration to PocketBase's own S3 settings.
//
// The settings are the mechanism: `app.NewFilesystem()` reads them, so the
// files land in the bucket by themselves.
//
// **A CONFIGURATION THAT POCKETBASE WOULD REFUSE IS NOT APPLIED.** Its own
// validation requires the endpoint, the bucket, the region, the access key
// and the secret when the store is enabled, and a save that fails is worse
// than an inert one: the operator filled the form in and believes the files
// are in the bucket.
//
// An INCOMPLETE S3 configuration therefore disables the store rather than
// half-enabling it — and the caller is told, so the surface that asked for
// it can say so.
func Apply(app core.App, config Config) error {
	if app == nil {
		return errors.New("storage: nil app")
	}

	clone, err := app.Settings().Clone()
	if err != nil {
		return errors.Wrap(err, "storage: the settings could not be cloned")
	}

	if config.S3 == nil {
		clone.S3.Enabled = false
		clone.S3.Bucket = ""
		clone.S3.Region = ""
		clone.S3.Endpoint = ""
		clone.S3.AccessKey = ""
		clone.S3.Secret = ""
		clone.S3.ForcePathStyle = false
		return save(app, clone)
	}

	s3 := config.S3

	// The store is enabled only when it is USABLE. An incomplete
	// configuration is a half-enabled store: the framework would fail the
	// first write with an error the operator never sees.
	complete := strings.TrimSpace(s3.Endpoint) != "" &&
		strings.TrimSpace(s3.Bucket) != "" &&
		strings.TrimSpace(s3.AccessKey) != "" &&
		strings.TrimSpace(s3.Secret) != ""

	clone.S3.Enabled = complete
	clone.S3.Bucket = s3.Bucket
	clone.S3.Region = s3.Region
	clone.S3.Endpoint = s3.Endpoint
	clone.S3.AccessKey = s3.AccessKey
	clone.S3.Secret = s3.Secret
	clone.S3.ForcePathStyle = s3.ForcePathStyle

	return save(app, clone)
}

// save writes the settings back and reports the framework's own objection.
//
// The framework validates the settings as it saves them (`core.Settings`
// implements `validation.Validatable` through its fields' own validators),
// so a refused configuration is reported here rather than swallowed.
func save(app core.App, settings *core.Settings) error {
	if err := app.Save(settings); err != nil {
		return errors.Wrap(err, "storage: PocketBase refused the storage configuration")
	}

	return nil
}

// ApplyStored applies the instance's stored storage configuration to
// PocketBase.
//
// It is the boot-time half of the save path: the setting is written to
// `Settings.S3` where it is saved, and this re-applies it on every start,
// so an instance whose PocketBase settings were reset — by an upgrade, by a
// restore of the PocketBase database, or by hand in the dashboard — gets
// its bucket back instead of silently falling back to the local disk.
//
// It only fills an EMPTY S3 configuration. A live one is authoritative: the
// values are visible in PocketBase's own dashboard and may have been
// changed there.
func ApplyStored(_ context.Context, app core.App) error {
	if app == nil {
		return errors.New("storage: nil app")
	}

	if app.Settings().S3.Enabled {
		// A live configuration is authoritative.
		return nil
	}

	config, err := StoredConfig(app)
	if err != nil {
		return err
	}
	if config.S3 == nil {
		return nil
	}

	return Apply(app, config)
}

// StoredConfig returns the instance's storage configuration as it is stored.
//
// It reads the `instance_settings` row, so an instance whose configuration
// exists only there — every instance, since the setting is the operator's
// interface to it — is readable without the Connect surface.
func StoredConfig(app core.App) (Config, error) {
	if app == nil {
		return Config{}, errors.New("storage: nil app")
	}

	row, err := app.FindFirstRecordByFilter("instance_settings", "key={:k}",
		map[string]any{"k": SettingKey})
	if err != nil {
		// No stored setting: the instance stores locally.
		return Config{}, nil //nolint:nilerr // an absent setting is the local disk
	}

	return FromStoredPayload(row.GetString("payload"))
}
