// Package ledger is the forum's points ledger.
//
// It is a double-entry, append-only accounting system for the forum's
// internal points: every movement of value is one immutable transaction
// between two accounts of equal amount, so the platform's total supply is a
// constant and any discrepancy is detectable.
//
// # The five properties the design is built on
//
//  1. **The ledger is the single source of truth.** An account's balance is
//     the sum of its immutable rows. The `ledger_accounts.balance` column is
//     a CACHE for rendering, and the hourly reconciliation is what keeps it
//     honest; no authorisation question is ever answered from it.
//  2. **Every settlement is idempotent.** Each transaction carries a unique
//     `idempotency_key`, enforced by a DATABASE index, so a retried request,
//     a double-dispatched event or two concurrent requests settle once.
//  3. **The ledger is immutable.** UPDATE and DELETE on `ledger_transactions`
//     are refused by database triggers, not by the absence of a Go code path.
//     A mistake is corrected by a REVERSAL entry, never by editing history.
//  4. **Consumption is two-phase.** A redemption FREEZES value into escrow,
//     then COMMITS or UNFREEZES it. The freeze is a real double-entry
//     movement, so held value is neither created nor destroyed.
//  5. **The footprint is small.** No cache, no goroutine, no queue: the
//     engine is a value over collection names, and the only background work
//     is three declared cron tasks the module installs on PocketBase's own
//     scheduler.
//
// # The compliance boundary
//
// This is a reputation and privilege system, NOT a financial asset:
//
//   - no member-to-member transfer — enforced in [Engine.Post], where a
//     transaction between two member accounts is refused, so the property
//     holds even if a future route tries to offer one;
//   - no recharge, withdrawal or cash exchange — there is no such route and
//     no setting that enables one;
//   - no external trading or pricing — points exist only inside the forum.
//
// # Where the pieces live
//
//	ledger.go      the manifest and the wiring
//	constants.go   the vocabulary: actions, account kinds, statuses
//	collection.go  the six tables, their indexes and the immutability triggers
//	engine.go      THE CORE: the one writer, double-entry, idempotency
//	accounts.go    system and member accounts, balances, the platform total
//	rules.go       the rule layer: caps, cooldowns, exclusions, anti-brush
//	freeze.go      the two-phase freeze / commit / unfreeze workflow
//	redeem.go      the privilege catalogue and the redemption workflow
//	admin.go       manual adjustment, batch, forced freeze — all audited
//	levels.go      the level ladder, derived from accumulated points
//	reconcile.go   the three cron tasks and the discrepancy reporting
//	audit.go       the audit trail
//	events.go      the bus subscriptions
//	handlers.go    the REST API
//	attributes.go  the user and forum-document attributes the SPA reads
package ledger

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"
)

// PluginID is the plugin's id.
//
// It is `riff/ledger` rather than an upstream Flarum extension's id because
// there IS no upstream points-ledger extension: this is a native
// capability of this forum, not a port. The flattened id (`riff-ledger`) is
// what the admin application keys the extension by, what the cron job ids
// are prefixed with, and what the setting keys are prefixed with.
const PluginID = "riff/ledger"

// Version is the plugin's version.
const Version = "1.0.0"

// The logical collection names the plugin owns.
//
// They are resolved through the module's registry at Register time, which
// is what gives them the forum's own prefix (`forum_` by default).
const (
	accountsCollection     = "ledger_accounts"
	transactionsCollection = "ledger_transactions"
	freezesCollection      = "ledger_frozen_records"
	rulesCollection        = "ledger_point_rules"
	levelsCollection       = "ledger_user_levels"
	auditCollection        = "ledger_audit_logs"
	entitlementsCollection = "ledger_entitlements"
)

// GroupLookup reports the forum groups an account belongs to.
//
// It is a function rather than a direct dependency on the repository
// because the rule layer's group EXCLUSION needs the answer and the engine
// must stay testable without a forum. The module supplies the lookup.
type GroupLookup func(app core.App, userID string) ([]string, error)

// Plugin is the ledger plugin.
type Plugin struct {
	// manifest is the plugin's manifest.
	manifest plugin.Manifest
	// engine is the ledger core, built once at Register time.
	engine *Engine
	// app is the PocketBase app, captured at Boot for the bus handlers and
	// the cron tasks (neither of which has a request).
	app core.App
	// logger records the failures that must not be silent.
	logger Logger
	// groupLookup reports an account's forum groups, for rule exclusions.
	groupLookup GroupLookup
	// postsPhysical is the posts collection's real name.
	postsPhysical string
	// now is the clock, overridable in tests.
	now func() time.Time
}

// New returns the ledger plugin.
func New() *Plugin {
	return &Plugin{
		manifest: plugin.Manifest{
			ID:          PluginID,
			Name:        "Points Ledger",
			Version:     Version,
			CoreRequire: ">=2.0.0",
			Deps:        []string{},
			BackendKind: plugin.BackendStaticGo,
			Icon: plugin.Icon{
				BackgroundColor: "#1f8f5f",
				Glyph:           "fas fa-coins",
			},
		},
		now: time.Now,
	}
}

// Manifest describes the plugin.
func (p *Plugin) Manifest() plugin.Manifest { return p.manifest }

// Register declares the plugin's extenders.
//
// Nothing here has a side effect beyond resolving names: the migrations run
// when the module applies them, the routes when it mounts them, and the
// crons when it installs them on the app's scheduler.
func (p *Plugin) Register(_ context.Context, ext *plugin.Extenders) error {
	accounts := ext.Registry.Physical(accountsCollection)
	transactions := ext.Registry.Physical(transactionsCollection)
	freezes := ext.Registry.Physical(freezesCollection)
	rules := ext.Registry.Physical(rulesCollection)
	levels := ext.Registry.Physical(levelsCollection)
	audit := ext.Registry.Physical(auditCollection)
	entitlements := ext.Registry.Physical(entitlementsCollection)

	p.postsPhysical = ext.Registry.Physical("posts")

	if ext.Logger != nil {
		p.logger = ext.Logger
	} else {
		p.logger = slog.Default()
	}

	p.engine = &Engine{
		accounts:     accounts,
		transactions: transactions,
		freezes:      freezes,
		rules:        rules,
		levels:       levels,
		audit:        audit,
		entitlements: entitlements,
		logger:       p.logger,
	}

	// --- layer 1: the migrations ---------------------------------------
	//
	// The order is load-bearing: the accounts must exist before the
	// transactions that reference them, the transactions before the
	// freezes that name them, and the rules and levels before the seeds
	// that populate them.
	ext.AddMigration(plugin.Migration{
		Name: "create_accounts",
		Up: func(_ context.Context, app core.App) error {
			if err := createAccountsCollection(app, accounts); err != nil {
				return err
			}
			return markOwned(app, accounts)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "create_transactions",
		Up: func(_ context.Context, app core.App) error {
			if err := createTransactionsCollection(app, transactions, accounts); err != nil {
				return err
			}
			// The triggers are installed in their own step so an instance
			// that already HAS the collection (an upgrade) gets them too —
			// a migration that has been recorded does not re-run, so
			// folding them into the create step would leave an existing
			// ledger without its immutability guarantee.
			if err := installImmutabilityTriggers(app, transactions); err != nil {
				return err
			}
			return markOwned(app, transactions)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "create_frozen_records",
		Up: func(_ context.Context, app core.App) error {
			if err := createFrozenCollection(app, freezes, accounts); err != nil {
				return err
			}
			return markOwned(app, freezes)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "create_point_rules",
		Up: func(_ context.Context, app core.App) error {
			if err := createRulesCollection(app, rules); err != nil {
				return err
			}
			return markOwned(app, rules)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "create_user_levels",
		Up: func(_ context.Context, app core.App) error {
			if err := createLevelsCollection(app, levels); err != nil {
				return err
			}
			return markOwned(app, levels)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "create_audit_logs",
		Up: func(_ context.Context, app core.App) error {
			if err := createAuditCollection(app, audit); err != nil {
				return err
			}
			return markOwned(app, audit)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "create_entitlements",
		Up: func(_ context.Context, app core.App) error {
			if err := createEntitlementsCollection(app, entitlements); err != nil {
				return err
			}
			return markOwned(app, entitlements)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "seed_system_accounts",
		Up: func(_ context.Context, app core.App) error {
			return seedSystemAccounts(app, accounts)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "seed_default_rules",
		Up: func(_ context.Context, app core.App) error {
			return seedDefaultRules(app, rules)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "seed_default_levels",
		Up: func(_ context.Context, app core.App) error {
			return seedDefaultLevels(app, levels)
		},
	})

	// --- layer 2: the API ----------------------------------------------
	p.declareRoutes(ext)

	// --- layer 3: the attributes the SPA reads -------------------------
	p.declareAttributes(ext)

	// --- layer 4: the settings the admin portal shows ------------------
	declareSettings(ext)

	// --- layer 5: the schedules ----------------------------------------
	//
	// The module installs these on `app.Cron()`, which PocketBase starts on
	// OnServe and stops on OnBootstrapClear. A plugin's own goroutine would
	// have to reproduce that lifecycle and would leak in a test that tears
	// the app down mid-run.
	ext.AddCron(plugin.CronTask{
		ID:       CronReconcileBalancesID,
		Schedule: CronReconcileBalancesSchedule,
		Run:      p.scheduledReconcile,
	})
	ext.AddCron(plugin.CronTask{
		ID:       CronPlatformTotalID,
		Schedule: CronPlatformTotalSchedule,
		Run:      p.scheduledPlatformTotal,
	})
	ext.AddCron(plugin.CronTask{
		ID:       CronReleaseExpiredID,
		Schedule: CronReleaseExpiredSchedule,
		Run:      p.scheduledReleaseExpired,
	})

	// The frontend bundles, built by `scripts/build_flarum_spa.sh` into
	// `ui/dist/plugins/ledger/` and embedded by the forum's `//go:embed`.
	//
	// **THE `Locale` ENTRY IS NOT OPTIONAL.** The bundle's every label is a
	// `trans()` call into the `flarum-ledger.forum.*` namespace, and the
	// shell adds the core catalogue plus the ACTIVE locale's — neither of
	// which carries an extension's namespace. Without this the whole page
	// renders its raw keys ("flarum-ledger.forum.balance.available" where
	// "Available" belongs), with a clean console and every request answering
	// 200. `TestFrontendBundles_EveryPluginWithLabelsShipsItsCatalogue` pins
	// that the file is embedded and advertised.
	//
	// The ADMIN bundle carries no `trans()` at all: an extension's forum
	// catalogue is emitted for both frontends and the core's `admin-en.js`
	// holds only `core.*`, so a translated admin label would render raw
	// however many keys the catalogue held. Its labels are plain strings.
	ext.AddAsset(plugin.AssetBundle{
		PluginID: PluginID,
		Version:  Version,
		Forum:    "plugins/ledger/forum.js",
		Admin:    "plugins/ledger/admin.js",
		CSS:      "plugins/ledger/style.css",
		Locale:   "plugins/ledger/forum-en.js",
	})

	return nil
}

// Boot runs the plugin's startup work.
//
// The app is captured here rather than at Register time because a plugin's
// Register phase must not have side effects, and the bus subscription needs
// an app to read collections through.
func (p *Plugin) Boot(_ context.Context, ext *plugin.Extenders) error {
	if ext.Bus != nil {
		p.subscribe(ext.Bus)
	}

	if p.logger == nil {
		p.logger = slog.Default()
	}

	return nil
}

// Shutdown releases the plugin's resources.
//
// The plugin owns no goroutine, no cache and no connection, so there is
// nothing to release: the cron tasks belong to the app's scheduler and the
// bus subscriptions to the bus. That is deliberate — a plugin that owned
// resources would have a teardown path to get wrong.
func (*Plugin) Shutdown(_ context.Context, _ *plugin.Extenders) error { return nil }

// Bind installs the module's services.
//
// The module calls it while it mounts, handing over the app and the group
// lookup. It is a method rather than a constructor argument because the
// plugin is constructed by `defaultPlugins()` before the app exists.
func (p *Plugin) Bind(app core.App, groups GroupLookup) {
	p.app = app
	p.groupLookup = groups
	if p.engine != nil {
		p.engine.app = app
	}
}

// Engine exposes the ledger core, for the module's own wiring and for tests.
func (p *Plugin) Engine() *Engine { return p.engine }

// scheduledReconcile is the hourly cache check.
//
// A panic is recovered by the module's cron wrapper, which is what makes
// this safe to run while the app is shutting down.
func (p *Plugin) scheduledReconcile(ctx context.Context, app core.App) {
	report, err := p.engine.ReconcileBalances(ctx, app, true)
	if err != nil {
		p.logger.Error("ledger: the scheduled reconciliation failed", "error", err.Error())
		return
	}

	if len(report.Discrepancies) == 0 {
		return
	}

	p.logger.Warn("ledger: the reconciliation corrected a cached balance",
		"checked", report.Checked,
		"discrepancies", len(report.Discrepancies),
		"corrected", report.Corrected)
}

// scheduledPlatformTotal is the daily supply check.
func (p *Plugin) scheduledPlatformTotal(ctx context.Context, app core.App) {
	total, previous, drifted, err := p.engine.CheckPlatformTotal(ctx, app)
	if err != nil {
		p.logger.Error("ledger: the platform total could not be checked", "error", err.Error())
		return
	}

	if drifted {
		p.logger.Error("ledger: the platform's total point supply changed",
			"previous", previous, "current", total.Sum,
			"accounts", total.Accounts, "transactions", total.Transactions)
		return
	}

	p.logger.Info("ledger: the platform total is unchanged",
		"total", total.Sum, "accounts", total.Accounts, "transactions", total.Transactions)
}

// scheduledReleaseExpired returns the value of every lapsed hold.
func (p *Plugin) scheduledReleaseExpired(ctx context.Context, app core.App) {
	released, err := p.engine.ReleaseExpired(ctx, app, p.now(), 100)
	if err != nil {
		p.logger.Error("ledger: the expired freezes could not be released", "error", err.Error())
		return
	}

	if released > 0 {
		p.logger.Info("ledger: expired freezes were released", "count", released)
	}
}

// declareSettings declares the settings the plugin READS.
//
// A setting the plugin does not read is NOT declared: the admin portal
// would show a control that changes nothing, which is worse than an absent
// one. The costs are declared because [Engine.PrivilegeCosts] reads them.
func declareSettings(ext *plugin.Extenders) {
	fields := []plugin.SettingField{
		{
			Key:     SettingLedgerEnabled,
			Label:   "Award points for forum activity",
			Type:    "bool",
			Default: "1",
		},
	}

	for _, entry := range privilegeCatalogue {
		fields = append(fields, plugin.SettingField{
			Key:     entry.costSetting,
			Label:   "Cost in points: " + humanPrivilege(entry.privilege),
			Type:    "number",
			Default: defaultCostFor(entry.privilege),
		})
	}

	for _, entry := range privilegeCatalogue {
		fields = append(fields, plugin.SettingField{
			Key:     entry.daysSetting,
			Label:   "Days it lasts (0 = permanent): " + humanPrivilege(entry.privilege),
			Type:    "number",
			Default: defaultDaysFor(entry.privilege),
		})
	}

	ext.AddSettings(plugin.SettingsSchema{Fields: fields})
}

// humanPrivilege renders a privilege key for a settings label.
func humanPrivilege(privilege string) string {
	switch privilege {
	case PrivilegePinDiscussion:
		return "pin a discussion"
	case PrivilegeCustomTitle:
		return "custom title"
	case PrivilegeSignature:
		return "signature"
	case PrivilegeSpecialGroup:
		return "privileged group"
	default:
		return privilege
	}
}

// unusedHTTP keeps the net/http import honest for the route declarations.
var _ = http.MethodGet

// unusedAPI keeps the api import honest for the attribute declarations.
var _ = api.TypeUser

// unusedRepository keeps the repository import honest for the shared users
// collection reference in the migrations.
var _ = repository.SharedUsersCollection
