package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
)

// addRemoteURLColumns adds an optional text column `remote_url` to
// the `patches` and `samples` collections. The column stored the
// public URL of the file when it had been mirrored to a remote
// storage backend (S3, R2, MinIO) by the storage bridge hook in
// pb/hooks/storage_bridge.go.
//
// **THE BRIDGE IS GONE, AND SO IS THE COLUMN.** The bridge uploaded the
// bytes by hand and nothing ever read the URL it recorded, so the
// configured backend duplicated the bytes and changed nothing an operator
// could observe. PocketBase's own filesystem is S3-aware
// (`app.NewFilesystem()` reads `app.Settings().S3`), and the instance's
// storage setting is written to it where the setting is saved
// (`pb/storage`) — so the files land in the bucket by themselves.
//
// The column is removed by 1960000000_drop_remote_url. This migration is
// left in place rather than deleted: on an existing instance it is already
// recorded as applied, and removing the file would look like a missing
// migration to PocketBase's runner.
//
// This migration is idempotent: it skips collections that already
// have the column, and it leaves the column empty on existing rows.
func init() {
	migrations.Register(func(txApp core.App) error {
		for _, name := range []string{"patches", "samples"} {
			coll, err := txApp.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			if coll.Fields.GetByName("remote_url") != nil {
				// Column already present; nothing to do.
				continue
			}
			coll.Fields.Add(&core.TextField{
				Name:     "remote_url",
				Required: false,
				Max:      2048,
			})
			if err := txApp.Save(coll); err != nil {
				return err
			}
		}
		return nil
	}, func(txApp core.App) error {
		// Down-migration: drop the column from both collections.
		// We swallow the "field not found" error because the
		// column may never have been added.
		for _, name := range []string{"patches", "samples"} {
			coll, err := txApp.FindCollectionByNameOrId(name)
			if err != nil {
				continue
			}
			if coll.Fields.GetByName("remote_url") == nil {
				continue
			}
			coll.Fields.RemoveByName("remote_url")
			_ = txApp.Save(coll)
		}
		return nil
	})
}
