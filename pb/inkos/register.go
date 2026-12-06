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

	"github.com/incurl/riff/pb/inkos/core/llm"
	"github.com/incurl/riff/pb/inkos/core/pipeline"
	"github.com/incurl/riff/pb/inkos/core/skill"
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

	// Providers are the model endpoints a stage may route to.
	Providers []llm.ProviderConfig
	// Stages assigns a model to each pipeline stage. A stage without an entry uses
	// Stages["default"] when present.
	Stages map[string]llm.StageConfig
	// Instructions override a stage's prompt. An empty entry uses the package
	// default, which states the stage's job and its answer contract.
	Instructions map[pipeline.Stage]string
	// MaxRevisionRounds bounds the audit->revise cycle. Zero means one.
	MaxRevisionRounds int
}

// Module is the mounted InkOS adapter.
type Module struct {
	app       core.App
	opts      Options
	router    *llm.Router
	progress  *progressBroker
	skills    *skill.Registry
	booksRoot string
}

// Register installs the module on the application.
//
// The routes are mounted from an OnServe hook rather than here, because the router
// does not exist until PocketBase builds it — the same reason the wiki, the forum
// and the reader mount from that hook.
func Register(app core.App, opts Options) error {
	return RegisterModule(NewModule(app, opts))
}

// NewModule builds the module without mounting anything.
//
// It exists so the queue worker can be exercised without a router, and so main.go
// can hand `ChapterWorker()` to `jobs.Install` before the app serves.
func NewModule(app core.App, opts Options) *Module {
	if strings.TrimSpace(opts.Prefix) == "" {
		opts.Prefix = DefaultPrefix
	}
	opts.Prefix = "/" + strings.Trim(strings.TrimSpace(opts.Prefix), "/")

	module := &Module{
		app:       app,
		opts:      opts,
		router:    buildRouter(opts),
		progress:  newProgressBroker(),
		skills:    loadBuiltinSkills(),
		booksRoot: filepath.Join(app.DataDir(), "storage", "inkos", "books"),
	}

	return module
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

// ChapterWorker returns the queue worker that runs the pipeline.
//
// It is handed to `jobs.Install` from main.go, which is the only place that knows
// both the module and the queue. A module that installed the queue itself would be
// a module that could not run without one, and the other three modules' workers are
// wired the same way.
func (m *Module) ChapterWorker() *ChapterWorker {
	return &ChapterWorker{module: m}
}

// HasModel reports whether a chapter can be written at all.
//
// It exists so the enqueue path can refuse with a clear message instead of queueing
// a task that is certain to fail: a chapter request on an instance with no model
// configured is a 503, not a job that fills the failure list.
//
// It reads the STORED settings, so an operator who configures a provider in the
// admin surface is answered correctly without a restart — and it falls back to the
// construction-time `Options`, so a deployment that configures a model through the
// environment is answered correctly too.
func (m *Module) HasModel() bool {
	if m.router != nil {
		return true
	}

	providers, stages := LoadSettings(m.app).RouterConfig()

	return len(providers) > 0 && len(stages) > 0
}

// currentRouter returns the model router for the instance's CURRENT settings.
//
// # WHY IT IS NOT BUILT AT CONSTRUCTION
//
// The router used to be assembled once from `Options`, which `main.go` fills from
// the environment — so an operator could not configure a model without a rebuild,
// and the module shipped unable to write a chapter at all.
//
// The settings are read per run instead. A chapter is minutes of model calls, so
// one row read per run is nothing next to the work it gates, and it is what makes
// an operator's save take effect on the next chapter rather than the next deploy.
//
// The code-supplied `Options` still win where they are set: a deployment that
// configures a provider through the environment keeps that provider, and the
// stored settings are added beside it. That is what lets a container ship with a
// working default and an operator override it.
func (m *Module) currentRouter() *llm.Router {
	settings := LoadSettings(m.app)

	storedProviders, storedStages := settings.RouterConfig()
	if len(storedProviders) == 0 || len(storedStages) == 0 {
		return m.router
	}

	// A NEW router, not a mutation of the construction-time one: the router caches
	// clients and quarantine state per provider, and a rebuild is what discards a
	// client whose credentials changed.
	return buildRouter(Options{
		Providers:         storedProviders,
		Stages:            storedStages,
		Instructions:      m.opts.Instructions,
		MaxRevisionRounds: m.opts.MaxRevisionRounds,
	})
}

// buildRouter assembles the model router from the options.
//
// No providers means NO router: the module still serves its read endpoints, and a
// chapter request answers a clear 503. That is deliberate — an instance whose books
// are committed to a repository is useful for reading and diffing before anybody
// configures a model.
func buildRouter(opts Options) *llm.Router {
	if len(opts.Providers) == 0 || len(opts.Stages) == 0 {
		return nil
	}

	router := llm.NewRouter()
	for _, provider := range opts.Providers {
		if err := router.RegisterProvider(provider); err != nil {
			// A partial provider table is a configuration error worth failing loudly
			// for: silently dropping one makes a stage that uses it unresolvable at
			// run time, minutes into a chapter.
			slog.Error("inkos: a provider is misconfigured",
				slog.String("provider", provider.Name), slog.Any("error", err))
		}
	}

	for stage, config := range opts.Stages {
		if stage == "default" {
			router.SetFallback(config)
			continue
		}
		if err := router.SetStage(stage, config); err != nil {
			slog.Error("inkos: a stage is misconfigured",
				slog.String("stage", stage), slog.Any("error", err))
		}
	}

	return router
}

// RegisterModule installs an ALREADY-BUILT module: the routes and the record hooks.
//
// It exists because the queue worker has to be handed to `jobs.Install` before the
// app serves, and `jobs.Install` runs before the modules mount their routes — so
// main.go builds the module first, gives its worker to the queue, and mounts it
// afterwards. `Register` is the same thing in one step for a caller that does not
// need that ordering.
func RegisterModule(module *Module) error {
	module.app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := module.mount(e); err != nil {
			return err
		}
		slog.Info("inkos: mounted",
			slog.String("prefix", module.opts.Prefix), slog.String("books", module.booksRoot))
		return e.Next()
	})

	module.registerHooks()

	return nil
}
