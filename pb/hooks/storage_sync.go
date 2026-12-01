package hooks

import (
	"context"
	"log/slog"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/storage"
)

// registerStorageSettingsSync applies the stored storage setting to
// PocketBase's S3 configuration on boot.
//
// PocketBase owns the filesystem (`app.NewFilesystem()` reads
// `app.Settings().S3`), and the instance's STORAGE setting is written to
// it where the setting is saved (`pb/connect/instance_settings_storage.go`).
//
// This is the boot-time half of that: it re-applies the stored setting on
// every start, so an instance whose PocketBase settings were reset — by an
// upgrade, by a restore of the PocketBase database, or by hand in the
// dashboard — gets its bucket back instead of silently falling back to the
// local disk.
//
// It only fills an EMPTY S3 configuration: a live one is authoritative,
// because the values are visible in PocketBase's own dashboard and may have
// been changed there.
func registerStorageSettingsSync(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		defer func() { _ = e.Next() }()

		if err := storage.ApplyStored(context.Background(), e.App); err != nil {
			slog.Warn("storage: the stored storage setting could not be applied",
				slog.String("error", err.Error()))
			return nil
		}

		if e.App.Settings().S3.Enabled {
			slog.Info("storage: the stored storage setting was applied to PocketBase's S3 configuration",
				slog.String("bucket", e.App.Settings().S3.Bucket))
		}

		return nil
	})
}
