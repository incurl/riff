package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
)

// createInkOSSettings holds the module's provider and stage configuration.
//
// # WHY THIS IS NOT `instance_settings`
//
// The provider rows carry an API KEY — a bearer credential for a model endpoint.
// `instance_settings` is the instance's SHARED settings table, and it is read by
// the umbrella title, the mailer, the reader and the download signer. A credential
// belonging to one module does not belong there: a reader of that table is a
// reader of every module's settings.
//
// It is also not a second copy of a secret that already exists. The module stores
// its OWN credential in its OWN collection, scoped to its OWN surface.
//
// # EVERY RULE IS NIL
//
// Server-only on every verb, like the other three `inkos_*` collections and
// `bark_devices`. The collection REST API therefore refuses everybody but a
// superuser, and the module's own handler is the authority on who may write it.
// A rule string a caller could probe is the wrong place to decide who may read a
// credential.
//
// # ONE ROW, ONE KEY
//
// A single row with `key = "PROVIDERS"`, so the row is found by a key rather than
// by an id an operator would have to know. The payload is the JSON document the
// module's settings type defines.
func init() {
	migrations.Register(runCreateInkOSSettings, func(txApp core.App) error {
		collection, err := txApp.FindCollectionByNameOrId("inkos_settings")
		if err != nil {
			return err
		}
		return txApp.Delete(collection)
	})
}

// runCreateInkOSSettings creates the settings collection.
//
// It is a named function so the idempotency test can call it directly, matching
// the pattern the other collection migrations use.
func runCreateInkOSSettings(txApp core.App) error {
	if existing, err := txApp.FindCollectionByNameOrId("inkos_settings"); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection("inkos_settings")

	collection.Fields.Add(&core.TextField{Name: "key", Required: true, Max: 32})
	collection.Fields.Add(&core.JSONField{Name: "payload", Required: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	// One row per key: the second write to a key is an UPDATE, never a second row
	// whose precedence would be decided by the database's row order.
	collection.AddIndex("idx_inkos_settings_key", true, "key", "")

	return txApp.Save(collection)
}
