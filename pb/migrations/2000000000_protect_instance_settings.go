package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
	"github.com/pocketbase/pocketbase/tools/types"
)

// protectInstanceSettings stops the instance's secrets from being world-readable.
//
// # What was wrong
//
// The `instance_settings` collection shipped with PUBLIC rules:
//
//	is.ListRule = types.Pointer("")
//	is.ViewRule = types.Pointer("")
//
// The empty string is PocketBase for "everyone", and PocketBase's own record CRUD
// API (`GET /api/collections/instance_settings/records`) evaluates those rules. So an
// ANONYMOUS caller could read every row, payload and all.
//
// The payload is where the instance's secrets live:
//
//	AI                    -> providers[].api_key
//	STORAGE               -> s3.access_key_secret
//	NOTIFICATION          -> smtp.password
//	DOWNLOAD_SIGNING_KEY  -> the HMAC key that signs download URLs
//
// Measured, before this migration, on a booted instance:
//
//	GET /api/collections/instance_settings/records        (no credential)
//	200 {"items":[{"key":"AI","payload":{"api_key":"sk-SECRET-KEY"}}, ...]}
//
// The Connect surface (`GetInstanceSetting`) leaked the same key for the same reason:
// the proto marks `api_key` INPUT_ONLY and comments that it "is never returned", but
// the converter never cleared it, and the field `api_key_set` that would have told
// the client a key IS stored was never set either.
//
// # Why the rules can simply be tightened
//
// Nothing reads this collection over the REST API. The SPA reads instance settings
// through the Connect surface (`batchGetInstanceSettings` / `getInstanceSetting` in
// web/src/contexts/InstanceContext.tsx), and every in-process reader — the umbrella
// title, the mailer, the miniflux settings, the download signer — goes through
// `app.FindFirstRecordByFilter`, which does NOT consult the rule engine.
//
// So the public rules served no reader at all. They were an accident: the migration
// that created the collection copied the "public so the SPA can read settings on first
// paint" idea from a world where the payload held no secrets.
//
// The rules below are the ones the collection's own UPDATE rule already used, and
// the ones `user_settings` uses for the same purpose:
//
//	ListRule/ViewRule: "@request.auth.isSuperuser = true"
//	CreateRule:         nil (server-only; the Connect handler is the authority)
//	UpdateRule:         "@request.auth.isSuperuser = true"
//	DeleteRule:         "@request.auth.isSuperuser = true"
//
// Idempotency: a no-op when the rules are already the superuser-only ones.
func init() {
	migrations.Register(runProtectInstanceSettings, func(txApp core.App) error {
		// The DOWN migration restores the rules the collection shipped with, so a
		// rollback is a true rollback. Restoring the TIGHTENED rules here would be a
		// down migration that changes nothing, which reads as "the rollback worked".
		//
		// It also restores the leak. That is the honest meaning of undoing this
		// migration: the operator who rolls it back has decided the public read is
		// wanted, and the instance is no worse than it was before the upgrade.
		col, err := txApp.FindCollectionByNameOrId("instance_settings")
		if err != nil {
			return err //nolint:nilerr // the collection is missing: nothing to restore
		}

		public := types.Pointer("")

		col.ListRule = public
		col.ViewRule = public
		col.CreateRule = nil
		col.UpdateRule = types.Pointer("@request.auth.isSuperuser = true")
		col.DeleteRule = types.Pointer("@request.auth.isSuperuser = true")

		return txApp.Save(col)
	})
}

// runProtectInstanceSettings closes the collection's rules to superusers.
//
// It is a named function so the test can apply it to an instance whose rules were
// put back to public, which is the state an upgraded instance is in.
func runProtectInstanceSettings(txApp core.App) error {
	col, err := txApp.FindCollectionByNameOrId("instance_settings")
	if err != nil {
		// The collection does not exist yet on a fresh install; its own create
		// migration owns the schema and is corrected there too.
		return nil //nolint:nilerr // an absent collection is a state, not a failure
	}

	superuserOnly := types.Pointer("@request.auth.isSuperuser = true")

	if col.ListRule != nil && *col.ListRule == *superuserOnly &&
		col.ViewRule != nil && *col.ViewRule == *superuserOnly {
		return nil
	}

	col.ListRule = superuserOnly
	col.ViewRule = superuserOnly
	col.CreateRule = nil
	col.UpdateRule = superuserOnly
	col.DeleteRule = superuserOnly

	return txApp.Save(col)
}
