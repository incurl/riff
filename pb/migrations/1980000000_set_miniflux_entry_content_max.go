package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
)

// minifluxEntryContentMax bounds an entry's stored body.
//
// # Why a bound at all, when the field had none
//
// `content` is the sanitized article body — the largest column in the port by a
// wide margin, and the one written on every poll. Unbounded, a feed can hand the
// instance an article of arbitrary size, and it lands in the SQLite row with nothing
// to stop it.
//
// # Why this number
//
// A very long magazine feature is a few hundred kilobytes of HTML, so the bound
// wants to clear any real article while keeping the worst case for one row
// bounded. 360,000 characters does: it is an order of magnitude above ordinary
// entries and still well past the longest real article. It is a ceiling, not a
// target — an ordinary entry is two or three orders of magnitude under it.
//
// NOTE that PocketBase counts this in CHARACTERS (runes), not bytes, and that a body
// OVER the limit is REJECTED by field validation rather than truncated — an entry
// that exceeds it will not save. See the port's handling for what that means for a
// poll.
const minifluxEntryContentMax = 360000

// runSetMinifluxEntryContentMax applies the bound to an EXISTING instance.
//
// The create migration already declares it, but a migration that has been recorded
// does not run again — so an instance created before this change would keep the
// unbounded field forever. That is the same trap the forum's `add_shared_column`
// documents, and the reason this is a separate step rather than an edit.
func runSetMinifluxEntryContentMax(txApp core.App) error {
	collection, err := txApp.FindCollectionByNameOrId("miniflux_entries")
	if err != nil {
		// The port is not installed. Nothing to widen, and not an error: a database
		// that never ran the create migration is a legitimate state.
		//nolint:nilerr // an absent collection is a state, not a failure
		return nil
	}

	field, ok := collection.Fields.GetByName("content").(*core.TextField)
	if !ok {
		// The column is gone or is not text any more. Leave it alone rather than
		// inventing a field of a different type.
		return nil
	}

	if field.Max == minifluxEntryContentMax {
		// Already applied — this migration runs once per instance, but a re-run after
		// a restore should not write the schema again for no reason.
		return nil
	}

	field.Max = minifluxEntryContentMax
	return txApp.Save(collection)
}

func init() {
	migrations.Register(runSetMinifluxEntryContentMax, func(txApp core.App) error {
		collection, err := txApp.FindCollectionByNameOrId("miniflux_entries")
		if err != nil {
			//nolint:nilerr // same: the down step is a no-op without the collection
			return nil
		}

		field, ok := collection.Fields.GetByName("content").(*core.TextField)
		if !ok {
			return nil
		}

		// Back to unbounded, which is what the field was before.
		field.Max = 0
		return txApp.Save(collection)
	})
}
