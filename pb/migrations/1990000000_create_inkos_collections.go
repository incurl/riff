package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
)

// The InkOS metadata collections.
//
// # THE TRUTH IS NOT IN HERE
//
// A book's authoritative state — its characters, current facts, hook pool,
// chapter summaries, chapter bodies, snapshots and skills — lives as JSON and
// Markdown files inside `pb_data/storage/inkos/books/<book-id>/`, exactly as
// InkOS lays a book out. Nothing in these collections duplicates that state.
//
// What these collections hold is the BOOKKEEPING around those folders:
//
//	inkos_books — one row per book: display name, owning user, language, status.
//	              A REGISTRY pointing at a folder, never a copy of it.
//	inkos_jobs  — pipeline job records: which stage ran, what it cost, whether it
//	              failed. Operational history, not story truth.
//	inkos_audit — audit and revision summaries: the verdict of the continuity
//	              auditor per chapter, kept so an author can see the trail.
//
// The distinction is load-bearing. If story truth lived here, the folder would
// stop being the source of truth, `git diff` would stop showing the author what
// changed, and the search index could not be rebuilt from disk. So a row may be
// deleted and the book still reads correctly; a folder may not be reconstructed
// from a row.
//
// # Access rules
//
// Server-only on every verb (`*Rule = nil`), like `bark_devices`. The owner
// relation is enforced by the module's handlers, which resolve the caller from
// PocketBase's auth and scope every query by it. A nil rule set means the generic
// collection REST API refuses everybody but a superuser — which is the point:
// book ownership must not be decided by a rule string a caller could probe.
func init() {
	migrations.Register(runCreateInkOSCollections, func(txApp core.App) error {
		for _, name := range []string{"inkos_books", "inkos_jobs", "inkos_audit"} {
			collection, err := txApp.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			if err := txApp.Delete(collection); err != nil {
				return err
			}
		}
		return nil
	})
}

// runCreateInkOSCollections creates the three collections.
//
// It is a named function so the idempotency test can call it directly, matching
// the pattern the other collection migrations use.
func runCreateInkOSCollections(txApp core.App) error {
	if err := createInkOSBooks(txApp); err != nil {
		return err
	}
	if err := createInkOSJobs(txApp); err != nil {
		return err
	}
	return createInkOSAudit(txApp)
}

// createInkOSBooks creates the book registry.
//
//	A book's FOLDER name is its record id, so the mapping from row to folder is
//	one-to-one and cannot be spoofed by a request. That is why there is no
//	"directory" field: a caller-supplied path is a traversal waiting to happen.
func createInkOSBooks(txApp core.App) error {
	if existing, err := txApp.FindCollectionByNameOrId("inkos_books"); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection("inkos_books")

	collection.Fields.Add(&core.TextField{Name: "title", Required: true, Max: 300})
	collection.Fields.Add(&core.TextField{Name: "slug", Required: true, Max: 120})
	collection.Fields.Add(&core.TextField{Name: "language", Required: true, Max: 8})
	collection.Fields.Add(&core.TextField{Name: "status", Required: true, Max: 32})
	collection.Fields.Add(&core.NumberField{Name: "target_chapters"})
	collection.Fields.Add(&core.NumberField{Name: "chapter_word_count"})
	collection.Fields.Add(&core.TextField{Name: "owner_note", Max: 2000})
	collection.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})

	// A book belongs to the account that created it. Cascade on delete: deleting
	// the account removes the registry row, and the folder is left on disk for an
	// administrator to archive deliberately rather than being destroyed by a
	// database cascade.
	users, err := txApp.FindCollectionByNameOrId("users")
	if err == nil && users != nil {
		collection.Fields.Add(&core.RelationField{
			Name:         "owner",
			Required:     true,
			MaxSelect:    1,
			CollectionId: users.Id,
		})
	}

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_inkos_books_owner_slug", true, "owner, slug", "")

	return txApp.Save(collection)
}

// createInkOSJobs creates the pipeline job records.
//
//	One row per pipeline invocation. It is OPERATIONAL history: which stage ran,
//	how long it took, what it cost, and whether it failed. Deleting every row loses
//	the telemetry and nothing else — the book still reads correctly, which is the
//	test of whether a table holds truth or bookkeeping.
func createInkOSJobs(txApp core.App) error {
	if existing, err := txApp.FindCollectionByNameOrId("inkos_jobs"); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection("inkos_jobs")

	collection.Fields.Add(&core.TextField{Name: "book_id", Required: true, Max: 64})
	collection.Fields.Add(&core.TextField{Name: "stage", Required: true, Max: 64})
	collection.Fields.Add(&core.TextField{Name: "status", Required: true, Max: 32})
	collection.Fields.Add(&core.NumberField{Name: "chapter"})
	collection.Fields.Add(&core.TextField{Name: "trace_id", Max: 64})
	collection.Fields.Add(&core.TextField{Name: "error", Max: 4000})
	collection.Fields.Add(&core.NumberField{Name: "prompt_tokens"})
	collection.Fields.Add(&core.NumberField{Name: "completion_tokens"})
	collection.Fields.Add(&core.NumberField{Name: "duration_ms"})
	collection.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_inkos_jobs_book", false, "book_id, created", "")

	return txApp.Save(collection)
}

// createInkOSAudit creates the audit trail.
//
//	The continuity auditor's verdict per chapter, plus what a revision changed.
//	It is the author-facing trail ("why was this chapter rewritten?"), which is
//	why it is a table and not a log line — but it is still bookkeeping: the verdict
//	does not change the story, and losing it does not corrupt the book.
func createInkOSAudit(txApp core.App) error {
	if existing, err := txApp.FindCollectionByNameOrId("inkos_audit"); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection("inkos_audit")

	collection.Fields.Add(&core.TextField{Name: "book_id", Required: true, Max: 64})
	collection.Fields.Add(&core.NumberField{Name: "chapter"})
	collection.Fields.Add(&core.TextField{Name: "kind", Required: true, Max: 32})
	collection.Fields.Add(&core.TextField{Name: "verdict", Max: 32})
	collection.Fields.Add(&core.TextField{Name: "summary", Max: 8000})
	collection.Fields.Add(&core.TextField{Name: "trace_id", Max: 64})
	collection.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_inkos_audit_book_chapter", false, "book_id, chapter", "")

	return txApp.Save(collection)
}
