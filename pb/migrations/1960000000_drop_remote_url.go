package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
)

// dropRemoteURLColumn removes the `remote_url` column from the `attachments`
// collection.
//
// The column was written by the storage bridge (`pb/hooks/storage_bridge.go`,
// October 2026), which uploaded the attachments to an S3-compatible bucket by
// hand and recorded the public URL in it.
//
// **NOTHING EVER READ THE COLUMN.** The bridge's own delete path was the
// only consumer, so the configured backend duplicated the bytes and changed
// nothing an operator could observe: the local copy stayed the one that was
// served, the avatars, the forum's uploads and the wiki's branding were not
// mirrored at all, and a file whose local copy disappeared 404ed despite the
// "remote" store.
//
// The bridge is gone. PocketBase's filesystem is S3-aware on its own
// (`app.NewFilesystem()` reads `app.Settings().S3`), and the instance's
// storage setting is written to it where the setting is saved
// (`pb/storage`). So the column has no writer and no reader, and it is
// removed rather than left to mislead the next reader into thinking a
// remote copy exists.
//
// The creating migrations are deliberately left in place rather than
// deleted: on an existing instance they are already recorded as applied,
// and removing the files would look like missing migrations to PocketBase's
// runner. A fresh install therefore adds the column and immediately drops
// it, which costs one no-op migration on a brand-new data directory and
// keeps the history honest.
//
// Both directions are idempotent: the drop skips a collection that does not
// exist and a column that is already gone, so re-running on any state is
// safe.
func init() {
	migrations.Register(dropRemoteURL, func(txApp core.App) error {
		// Irreversible by design: the URLs are the addresses of objects
		// in a bucket that the operator owns, and PocketBase's own S3
		// configuration is the record of where they live. Recreating an
		// empty column on rollback would leave an instance in the state
		// this migration exists to fix, so the down migration is a no-op.
		return nil
	})
}

// dropRemoteURL removes the `remote_url` column from the `attachments`
// collection.
func dropRemoteURL(txApp core.App) error {
	collection, err := txApp.FindCollectionByNameOrId("attachments")
	if err != nil {
		// Already gone — this is the fresh-install path, not an error.
		return nil
	}

	if collection.Fields.GetByName("remote_url") == nil {
		// Already dropped.
		return nil
	}

	collection.Fields.RemoveByName("remote_url")

	return txApp.Save(collection)
}
