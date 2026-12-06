// Package inkos is the PocketBase adapter for the InkOS writing pipeline.
//
// # What lives where
//
//	pb/inkos/core/…   the pure Go core (state, patches, projections, atomic
//	                  file transactions). It knows nothing about HTTP or
//	                  PocketBase, so every entry point — HTTP, MCP, a worker, a
//	                  future CLI — runs the SAME code.
//	pb/inkos/…        this package: routing, authentication, book-folder
//	                  resolution, and the record hooks.
//
// # The storage split, restated because it is the invariant everything else
// depends on
//
//	A book's TRUTH is the files in
//
//	    pb_data/storage/inkos/books/<book-id>/
//
//	laid out exactly as InkOS lays a book out, so the folder can be `git init`-ed,
//	diffed, branched and synced, and so an operator can edit it offline.
//
//	The `inkos_books` / `inkos_jobs` / `inkos_audit` collections are BOOKKEEPING:
//	a registry that maps an owner to a folder, plus job and audit history. No row
//	duplicates story state, and no handler reads story state from the database.
//
// # Why the folder name is the record id
//
// Because a caller-supplied directory is a path-traversal bug waiting to happen.
// The adapter derives the folder from the record id, which PocketBase generates
// and which the collection's unique index makes unambiguous per owner.
package inkos

import (
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/inkos/core/state"
)

// DefaultPrefix is the mount point the module uses when the host does not pick
// one.
const DefaultPrefix = "/ink"

// The collections this module owns.
const (
	collectionBooks = "inkos_books"
	collectionJobs  = "inkos_jobs"
	collectionAudit = "inkos_audit"
)

// Options configures the module.
type Options struct {
	// Prefix is the browser route path, `/ink` by default.
	Prefix string
	// Version is reported by the health endpoint.
	Version string
}

// Module is the mounted InkOS adapter.
type Module struct {
	app       core.App
	opts      Options
	booksRoot string
}

// Register installs the module on the application.
//
// The routes are mounted from an OnServe hook rather than here, because the router
// does not exist until PocketBase builds it — the same reason the wiki, the forum
// and the reader mount from that hook.
func Register(app core.App, opts Options) error {
	if strings.TrimSpace(opts.Prefix) == "" {
		opts.Prefix = DefaultPrefix
	}
	opts.Prefix = "/" + strings.Trim(strings.TrimSpace(opts.Prefix), "/")

	module := &Module{
		app:       app,
		opts:      opts,
		booksRoot: filepath.Join(app.DataDir(), "storage", "inkos", "books"),
	}

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := module.mount(e); err != nil {
			return err
		}
		slog.Info("inkos: mounted", slog.String("prefix", opts.Prefix), slog.String("books", module.booksRoot))
		return e.Next()
	})

	module.registerHooks()

	return nil
}

// BooksRoot returns the directory holding every book folder.
//
// It is exported so an operator surface (and the tests) can report it without
// re-deriving the layout, and so nothing else in the codebase hardcodes it.
func (m *Module) BooksRoot() string { return m.booksRoot }

// bookDir resolves one book's folder.
//
// The id comes from a record the database generated, and it is validated again
// here: a book id that could escape the books root would let a request read or
// write anywhere the process can, which is exactly why the folder is derived
// rather than stored.
func (m *Module) bookDir(bookID string) (string, error) {
	trimmed := strings.TrimSpace(bookID)
	if trimmed == "" {
		return "", errInvalidBookID
	}
	if trimmed != filepath.Base(trimmed) || strings.ContainsAny(trimmed, `/\`) || trimmed == "." || trimmed == ".." {
		return "", errInvalidBookID
	}
	return filepath.Join(m.booksRoot, trimmed), nil
}

// stateStore returns the store for one book.
func (m *Module) stateStore(bookID string) (*state.Store, error) {
	directory, err := m.bookDir(bookID)
	if err != nil {
		return nil, err
	}
	return state.NewStore(directory), nil
}
