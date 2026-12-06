package inkos

import (
	"github.com/pocketbase/pocketbase/core"
)

// registerHooks installs the guards that protect the registry row.
//
// # Why these are hooks and not handler code
//
// Because the row can also be edited through PocketBase's own admin UI, a
// migration, or a script — none of which goes through this module's handlers. A
// guard in the handler would protect one path; a hook protects the row.
//
// They guard OWNERSHIP and IDENTITY, never story content: the truth lives in the
// files, and a hook that wrote story state would be a second source of truth.
func (m *Module) registerHooks() {
	m.app.OnRecordUpdateRequest(collectionBooks).BindFunc(func(e *core.RecordRequestEvent) error {
		original := e.Record.Original()

		// The id is the FOLDER NAME. Changing it would leave the book's files
		// behind under the old name and point the row at nothing.
		if original != nil && original.Id != e.Record.Id {
			return e.BadRequestError("a book's id cannot change: it names its folder", nil)
		}

		// Ownership is not transferable through an ordinary update. Handing a book
		// to another account is an administrative act, not a field an editor.
		if original != nil && original.GetString("owner") != e.Record.GetString("owner") {
			return e.ForbiddenError("a book's owner cannot be changed", nil)
		}

		return e.Next()
	})

	// The settings cache is invalidated by a RECORD hook, not by the handler: a
	// migration, a script, a direct edit and this module's own route all write the
	// row, and only a record hook sees all of them.
	installSettingsInvalidation(m.app)
}
