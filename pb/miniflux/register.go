package miniflux

import (
	"log/slog"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// Register mounts the Miniflux port on an app.
//
// Everything is built from the OnServe hook rather than from here: the app is
// not bootstrapped yet when this runs, so the collections may not be migrated
// and a lookup would panic. OnServe runs after the bootstrap and after the
// migrations, which is when the six `miniflux_*` collections are guaranteed to
// exist — the same reason pb/leafwiki and pb/bark build themselves there.
//
// The lifecycle is:
//
//   - the settings are read ONCE at mount (and re-read on a save, through the
//     invalidation hook), so a poll uses the values the operator last saved;
//   - the cron job is added to PocketBase's own scheduler, which starts here and
//     stops on `OnBootstrapClear`;
//   - the routes are mounted on the app's router.
//
// Nothing needs a shutdown of its own: the queue's lifecycle belongs to pb/jobs
// (started on OnServe, drained on `OnBootstrapClear` and `OnTerminate`), and the
// cron's belongs to PocketBase. That is the whole point of not writing a second
// poller.
func Register(app core.App, opts Options) error {
	if app == nil {
		return errors.New("miniflux: nil app")
	}

	if opts.Prefix == "" {
		opts.Prefix = DefaultPrefix
	}
	opts.Prefix = "/" + strings.Trim(opts.Prefix, "/")
	if opts.Version == "" {
		opts.Version = "dev"
	}

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		module, err := newModule(app, opts)
		if err != nil {
			return err
		}

		if err := module.mount(e.Router); err != nil {
			return err
		}

		if err := module.installScheduler(); err != nil {
			return err
		}

		slog.Info("miniflux: mounted",
			slog.String("prefix", opts.Prefix),
			slog.Bool("fetch_enabled", module.settings.FetchEnabled),
			slog.Int("batch_size", module.settings.BatchSize),
		)

		return e.Next()
	})

	return nil
}

// DefaultPrefix is the mount point the module uses.
//
// The path is `/flux` (the operator's chosen name) while the package and its
// collections are named for Miniflux, which is what it is a port of. The two
// differ deliberately: the URL is a product decision, the code and the tables are
// named after the thing they came from.
const DefaultPrefix = "/flux"

// Options configures the module.
//
// The zero value is valid and gives the defaults riff uses: mounted at /flux,
// with the settings read from the instance's own settings row.
type Options struct {
	// Prefix is the URL prefix the module is mounted at. Defaults to /flux.
	// A trailing slash is ignored.
	Prefix string

	// Version is reported by the status endpoint. Defaults to "dev".
	Version string
}

// newModule builds the module's services.
//
// The settings are loaded here rather than lazily so a settings read failure is a
// MOUNT failure: an instance whose settings row cannot be decoded should say so
// at boot rather than polling with defaults an operator never chose.
func newModule(app core.App, opts Options) (*Module, error) {
	settings, err := LoadSettings(app)
	if err != nil {
		return nil, errors.Wrap(err, "miniflux: could not load the settings")
	}

	m := &Module{
		app:      app,
		store:    NewStore(app),
		settings: settings,
		opts:     opts,
	}

	// The sanitizer's and the rewrite rules' settings are package-level values in
	// their own packages (they are read from deep inside a rule table, so
	// threading them through every signature would be a larger change than the
	// setting). Installing them here is what keeps them in step with the instance
	// — and the invalidation hook reinstalls them on a save.
	m.applySettingsToPackages()

	// The settings cache must be dropped when the row is written, whichever path
	// writes it.
	installSettingsInvalidation(app)

	return m, nil
}
