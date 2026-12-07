package ledger

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/repository"
)

// The plugin's collections.
//
// Every one carries the forum's own prefix (`forum_` by default), resolved
// through the module's registry at Register time — NOT `ExtensionPhysical`,
// because that form embeds the plugin slug and a slug containing a hyphen
// fails PocketBase's collection-name rule (`^\w+$`), which aborts the
// bootstrap with "name: must be in a valid format".
//
// **Every collection's CRUD rules are `nil`.** The rules are not a
// convenience here, they are a security boundary: `ledger_transactions` is
// immutable and `ledger_accounts` holds the balances, so a caller that
// reached PocketBase's own record API could mint points, rewrite history or
// read another member's balance. Every write and every read therefore goes
// through this plugin's own routes, which apply the forum's permission
// model — exactly the arrangement the likes and gamification plugins use.

// createAccountsCollection creates the account table.
//
// An account is a NODE in the double-entry graph: every movement of value
// is one transaction between two accounts, so an account's balance is
// always derivable from the transactions that touch it.
//
// **THE `balance` COLUMN IS A CACHE, NOT THE TRUTH.** The ledger is the
// single source of truth, and the balance column exists so a page that
// renders twenty members does not sum twenty transaction histories. The
// hourly reconciliation cron recomputes it from the ledger and corrects it
// when they disagree, and `ledger_audit_logs` records the correction.
func createAccountsCollection(app core.App, physical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	users, err := app.FindCollectionByNameOrId(repository.SharedUsersCollection)
	if err != nil {
		return errors.Wrap(err, "ledger: the shared users collection is missing")
	}

	collection := core.NewBaseCollection(physical)

	// The owner. A SYSTEM account (the reward pool, the liability account)
	// has none, which is what distinguishes it from a member's account.
	collection.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})

	// The account's kind — see the Account* constants. A select rather than
	// free text, because an unrecognised kind would be an account no rule
	// knows how to treat.
	collection.Fields.Add(&core.SelectField{
		Name:     "kind",
		Required: true,
		Values: []string{
			AccountUser, AccountRewardPool, AccountCompensation,
			AccountLiability, AccountPenalty, AccountEscrow,
		},
	})

	// A stable identifier for a SYSTEM account, so the code can find "the
	// reward pool" without knowing which row id this instance gave it.
	// Empty for a member's account, whose identity IS the user relation.
	collection.Fields.Add(&core.TextField{
		Name: "code",
		Max:  64,
	})

	// The CACHED balance. See the function comment: the ledger is the
	// truth, and this is what reconciliation verifies.
	collection.Fields.Add(&core.NumberField{
		Name: "balance",
	})

	// The cached lifetime totals, so the profile's "total earned / total
	// spent" does not scan the whole transaction history per member.
	// Recomputed from the ledger by the same reconciliation pass.
	collection.Fields.Add(&core.NumberField{Name: "total_in"})
	collection.Fields.Add(&core.NumberField{Name: "total_out"})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated_at", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	// ONE account per member per kind: without it a race could create two
	// accounts for one member, and every later read would pick one of them
	// arbitrarily — a balance that is sometimes right.
	collection.AddIndex("idx_"+physical+"_user_kind", true, "user, kind", "")
	// A system account is found by its code, and a duplicate code would
	// make "the reward pool" ambiguous.
	collection.AddIndex("idx_"+physical+"_code", false, "code", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// createTransactionsCollection creates the immutable ledger.
//
// This is the table the whole plugin exists for, and its shape is chosen
// for one property: **a row, once written, can never change.**
//
// The immutability is enforced by DATABASE TRIGGERS, not by the absence of
// an update path in Go. An application-level guarantee is a guarantee the
// next contributor can break by accident; a trigger cannot be bypassed by a
// migration, a script, PocketBase's own record API or a direct SQL
// statement. See `installImmutabilityTriggers`.
func createTransactionsCollection(app core.App, physical, accountsPhysical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	accounts, err := app.FindCollectionByNameOrId(accountsPhysical)
	if err != nil {
		return errors.Wrap(err, "ledger: the accounts collection must exist before the transactions")
	}

	collection := core.NewBaseCollection(physical)

	// The event that caused this transaction. Two settlements of the same
	// event are the same settlement.
	collection.Fields.Add(&core.TextField{
		Name:     "event_id",
		Required: true,
		Max:      191,
	})

	// The caller's idempotency key. It is what makes a retried request
	// safe, and it is UNIQUE — see the index below.
	collection.Fields.Add(&core.TextField{
		Name:     "idempotency_key",
		Required: true,
		Max:      191,
	})

	// The two legs. A transaction always has both, and their amounts are
	// equal — that is the double-entry invariant.
	collection.Fields.Add(&core.RelationField{
		Name:          "from_account",
		CollectionId:  accounts.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: false,
	})
	collection.Fields.Add(&core.RelationField{
		Name:          "to_account",
		CollectionId:  accounts.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: false,
	})

	// The amount, in whole points. A POSITIVE integer: the direction is
	// carried by the two accounts, never by a sign, so a sum over one
	// account's credits can never accidentally subtract.
	collection.Fields.Add(&core.NumberField{
		Name:     "amount",
		Required: true,
	})

	// The precision the amount was written at. It is 0 (whole points) and
	// recorded rather than assumed, so a future change of scale does not
	// silently reinterpret historical rows.
	collection.Fields.Add(&core.NumberField{Name: "precision"})

	collection.Fields.Add(&core.SelectField{
		Name:     "action_type",
		Required: true,
		Values: []string{
			ActionRegister, ActionDailySignIn, ActionCreateDiscussion,
			ActionCreatePost, ActionPostLiked, ActionPostFeatured,
			ActionPostPinned, ActionPostDeleted, ActionViolation,
			ActionReportValid, ActionReportInvalid, ActionAdminAdjust,
			ActionRedeem, ActionRedeemRefund, ActionFreeze,
			ActionUnfreeze, ActionFreezeCommit, ActionReverse,
			ActionExpire,
		},
	})

	// The business object this transaction is about — a post id, a
	// discussion id, a redemption id. Empty for a settlement with no
	// subject (a manual adjustment names the account instead).
	collection.Fields.Add(&core.TextField{Name: "business_target_id", Max: 191})

	collection.Fields.Add(&core.SelectField{
		Name:     "status",
		Required: true,
		Values:   []string{StatusPosted, StatusReversed},
	})

	collection.Fields.Add(&core.TextField{Name: "remark", Max: 500})

	collection.Fields.Add(&core.SelectField{
		Name:     "operator_type",
		Required: true,
		Values:   []string{OperatorSystem, OperatorAdmin, OperatorUser},
	})

	// The account that performed the operation. A SYSTEM settlement has
	// none; an administrator's manual adjustment has the administrator's
	// account id, which is why this is TEXT rather than a relation — the
	// administrator may be a `_superusers` record, which the `users`
	// collection does not hold.
	collection.Fields.Add(&core.TextField{Name: "operator_id", Max: 191})

	// The transaction this row REVERSES, for a reversal entry. It is the
	// only link back to a historical row, and it is what makes a
	// correction auditable without touching the original.
	collection.Fields.Add(&core.TextField{Name: "reverses", Max: 191})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	// IDEMPOTENCY IS THE DATABASE'S JOB. An application-level "have I
	// already settled this?" check loses to two concurrent requests; a
	// unique index cannot. The settlement path treats the resulting
	// constraint failure as "already settled" and returns the original
	// transaction, so a retried request is a no-op rather than a double
	// issuance.
	collection.AddIndex("idx_"+physical+"_idempotency", true, "idempotency_key", "")
	// An account's history is read newest-first by both the profile page
	// and the reconciliation, so the index carries the direction.
	collection.AddIndex("idx_"+physical+"_from", false, "from_account, created_at", "")
	collection.AddIndex("idx_"+physical+"_to", false, "to_account, created_at", "")
	collection.AddIndex("idx_"+physical+"_event", false, "event_id", "")
	collection.AddIndex("idx_"+physical+"_action", false, "action_type, created_at", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// createFrozenCollection creates the two-phase freeze records.
//
// A freeze row is the memory of a redemption in progress: how much was
// held, which business order it belongs to, when it expires and which phase
// it reached. Unlike a transaction it IS mutable, because its whole purpose
// is to record progress through phases — and the transactions it produced
// are what remain immutable.
func createFrozenCollection(app core.App, physical, accountsPhysical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	accounts, err := app.FindCollectionByNameOrId(accountsPhysical)
	if err != nil {
		return errors.Wrap(err, "ledger: the accounts collection must exist before the freezes")
	}

	users, err := app.FindCollectionByNameOrId(repository.SharedUsersCollection)
	if err != nil {
		return errors.Wrap(err, "ledger: the shared users collection is missing")
	}

	collection := core.NewBaseCollection(physical)

	// The freeze's serial number, which a caller quotes to commit or
	// unfreeze it. UNIQUE, so a serial can never address two freezes.
	collection.Fields.Add(&core.TextField{
		Name:     "freeze_sn",
		Required: true,
		Max:      191,
	})

	collection.Fields.Add(&core.RelationField{
		Name:          "account",
		CollectionId:  accounts.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: false,
	})
	collection.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})

	collection.Fields.Add(&core.NumberField{Name: "amount", Required: true})

	// The business order the freeze belongs to — a redemption id, or the
	// privilege name for a direct freeze. It is what ties the held value to
	// the thing it is held FOR.
	collection.Fields.Add(&core.TextField{Name: "business_order", Required: true, Max: 191})

	// The privilege the freeze is for, so a commit knows what to fulfil
	// without the caller repeating it.
	collection.Fields.Add(&core.TextField{Name: "privilege", Max: 64})

	// The idempotency key of the request that created the freeze, so a
	// retried freeze returns the existing one instead of holding the value
	// twice.
	collection.Fields.Add(&core.TextField{Name: "idempotency_key", Required: true, Max: 191})

	// When the hold lapses. An expired freeze is released by the
	// reconciliation cron, so a redemption that never reaches phase two
	// cannot hold a member's points forever.
	collection.Fields.Add(&core.DateField{Name: "expires_at"})

	collection.Fields.Add(&core.SelectField{
		Name:     "status",
		Required: true,
		Values:   []string{FreezeFrozen, FreezeCommitted, FreezeUnfrozen},
	})

	// The transactions each phase produced, so an auditor can walk from a
	// freeze to every movement of value it caused.
	collection.Fields.Add(&core.TextField{Name: "freeze_tx", Max: 191})
	collection.Fields.Add(&core.TextField{Name: "settle_tx", Max: 191})

	collection.Fields.Add(&core.TextField{Name: "remark", Max: 500})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated_at", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_"+physical+"_sn", true, "freeze_sn", "")
	collection.AddIndex("idx_"+physical+"_idempotency", true, "idempotency_key", "")
	// The expiry sweep reads exactly this: the still-frozen rows, oldest
	// deadline first.
	collection.AddIndex("idx_"+physical+"_status_expires", false, "status, expires_at", "")
	collection.AddIndex("idx_"+physical+"_user", false, "user, created_at", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// createRulesCollection creates the configurable settlement rules.
//
// A rule is the operator's lever: how many points an event is worth, how
// often it may fire, how much it may earn in a day, and which groups it
// does not apply to. The rows are data rather than code so an administrator
// can retune the economy without a deployment.
func createRulesCollection(app core.App, physical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection(physical)

	// The event the rule settles — one of the Action* constants. UNIQUE,
	// so an action cannot have two rules that both fire.
	collection.Fields.Add(&core.TextField{
		Name:     "action_type",
		Required: true,
		Max:      64,
	})

	collection.Fields.Add(&core.BoolField{Name: "enabled"})
	// NOT `Required`, for the same reason the level threshold is not: a
	// rule worth ZERO points is how an operator switches one off without
	// deleting its history, and a required zero is refused as blank. The
	// rule layer refuses to settle a zero-amount rule, so a stored zero
	// pays nothing rather than paying nothing silently.
	collection.Fields.Add(&core.NumberField{Name: "amount"})

	// How many times the action may settle for one member per day. Zero
	// means UNLIMITED, which is spelled out here because "0 means no
	// settlements" is the reading a careless operator would assume.
	collection.Fields.Add(&core.NumberField{Name: "daily_limit"})

	// The minimum seconds between two settlements of this action for one
	// member. Zero means no cooldown.
	collection.Fields.Add(&core.NumberField{Name: "cooldown_seconds"})

	// The most this action may earn for one member in a day. Zero means
	// UNLIMITED. This is the anti-brush ceiling that a cooldown alone
	// cannot provide: a cooldown of a second still earns 86 400 times a
	// day.
	collection.Fields.Add(&core.NumberField{Name: "daily_amount_limit"})

	// The groups the rule does NOT apply to — the moderators an operator
	// does not want earning points for doing their job, typically.
	collection.Fields.Add(&core.JSONField{Name: "excluded_groups"})

	collection.Fields.Add(&core.TextField{Name: "remark", Max: 500})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated_at", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_"+physical+"_action", true, "action_type", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// createLevelsCollection creates the level table.
//
// A level is a point threshold plus the privileges it confers. The level a
// member holds is DERIVED from their accumulated points, never stored as
// the authority — so a threshold change takes effect for everybody at once
// and cannot leave a member stranded in a level they no longer qualify for.
func createLevelsCollection(app core.App, physical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection(physical)

	collection.Fields.Add(&core.TextField{Name: "name", Required: true, Max: 191})
	collection.Fields.Add(&core.NumberField{Name: "level", Required: true})
	// The points a member must have accumulated to reach this level. The
	// accumulated total is what a member has EARNED, not what they hold:
	// spending points must not demote anybody.
	// **NOT `Required`, because ZERO IS THE ENTRY LEVEL'S THRESHOLD.**
	// PocketBase treats a required number of 0 as BLANK and refuses the
	// row, so marking this required makes the first rung of the ladder
	// unwritable and the seed fails on every fresh install.
	collection.Fields.Add(&core.NumberField{Name: "threshold"})

	// The privileges this level confers, as a JSON array of strings. The
	// privileges themselves are the forum's (a permission, a title), so
	// the list is data.
	collection.Fields.Add(&core.JSONField{Name: "privileges"})

	// The group a member at this level is placed in, when the level grants
	// one. TEXT rather than a relation, because the group may be removed
	// and a dangling relation would fail validation on read.
	collection.Fields.Add(&core.TextField{Name: "group_id", Max: 191})

	collection.Fields.Add(&core.TextField{Name: "color", Max: 32})
	collection.Fields.Add(&core.TextField{Name: "icon", Max: 64})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated_at", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	// One row per level number: two rows both claiming to be level 3 would
	// make a member's level ambiguous.
	collection.AddIndex("idx_"+physical+"_level", true, "level", "")
	collection.AddIndex("idx_"+physical+"_threshold", false, "threshold", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// createAuditCollection creates the audit trail.
//
// Every administrator action that changes the economy — a manual
// adjustment, a rule edit, a batch operation, a forced freeze — writes a
// row here with the operator and the reason. The `remark` is REQUIRED:
// an adjustment nobody can explain is the thing this table exists to
// prevent.
func createAuditCollection(app core.App, physical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	collection := core.NewBaseCollection(physical)

	collection.Fields.Add(&core.SelectField{
		Name:     "action",
		Required: true,
		Values: []string{
			"adjust", "batch_adjust", "freeze", "unfreeze",
			"rule_create", "rule_update", "rule_delete",
			"reconcile", "level_change",
		},
	})

	// The account that performed the operation. TEXT, not a relation: an
	// administrator may be a PocketBase `_superusers` record, which the
	// `users` collection does not hold, and a relation to a missing row
	// would make the audit write fail for the only account allowed to
	// perform the operation.
	collection.Fields.Add(&core.TextField{Name: "operator_id", Required: true, Max: 191})
	collection.Fields.Add(&core.TextField{Name: "operator_name", Max: 191})

	// The member or row the operation acted on.
	collection.Fields.Add(&core.TextField{Name: "target_id", Max: 191})
	collection.Fields.Add(&core.TextField{Name: "target_type", Max: 64})

	// The reason, REQUIRED. This is the whole point of the table.
	collection.Fields.Add(&core.TextField{Name: "remark", Required: true, Max: 500})

	// The change itself, as a JSON document: the amount, the rule's before
	// and after, the batch's member count.
	collection.Fields.Add(&core.JSONField{Name: "detail"})

	// The transaction rows the operation produced, so an auditor can walk
	// from a decision to the value it moved.
	collection.Fields.Add(&core.JSONField{Name: "transaction_ids"})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_"+physical+"_operator", false, "operator_id, created_at", "")
	collection.AddIndex("idx_"+physical+"_target", false, "target_id, created_at", "")
	collection.AddIndex("idx_"+physical+"_action", false, "action, created_at", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// createEntitlementsCollection creates the redeemed-privilege table.
//
// A redemption's EFFECT has to outlive its transaction: a custom title
// stays active after the points are spent, and a signature stays unlocked.
// This table is that effect, with its own expiry, and it is what the
// forum's serializers read to decide whether a member may use a privilege.
//
// It is separate from the freeze record because the two answer different
// questions: the freeze answers "was the value held, and how did it
// settle?", the entitlement answers "is this member allowed to do X right
// now?".
func createEntitlementsCollection(app core.App, physical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	users, err := app.FindCollectionByNameOrId(repository.SharedUsersCollection)
	if err != nil {
		return errors.Wrap(err, "ledger: the shared users collection is missing")
	}

	collection := core.NewBaseCollection(physical)

	collection.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})

	collection.Fields.Add(&core.SelectField{
		Name:     "privilege",
		Required: true,
		Values: []string{
			PrivilegePinDiscussion, PrivilegeCustomTitle,
			PrivilegeSignature, PrivilegeSpecialGroup,
		},
	})

	// The privilege's parameter: the title text, the discussion to pin.
	// Empty for a privilege that takes none.
	collection.Fields.Add(&core.TextField{Name: "value", Max: 500})

	// The freeze that paid for it, so an entitlement can always be traced
	// to the value that bought it.
	collection.Fields.Add(&core.TextField{Name: "freeze_sn", Max: 191})

	// When the entitlement lapses. Empty means PERMANENT (a custom title
	// does not expire), which is spelled out because a zero time would
	// otherwise read as "expired in the year 1".
	collection.Fields.Add(&core.DateField{Name: "expires_at"})

	collection.Fields.Add(&core.BoolField{Name: "active"})

	collection.Fields.Add(&core.AutodateField{Name: "created_at", OnCreate: true})
	collection.Fields.Add(&core.AutodateField{Name: "updated_at", OnCreate: true, OnUpdate: true})

	collection.ListRule = nil
	collection.ViewRule = nil
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil

	collection.AddIndex("idx_"+physical+"_user_privilege", false, "user, privilege, active", "")

	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "ledger: could not create the %q collection", physical)
	}

	return nil
}

// installImmutabilityTriggers makes `ledger_transactions` append-only.
//
// **WHY A TRIGGER AND NOT A GO CONVENTION.** The ledger's value is that a
// row cannot be changed after it is written, so "we never call update" is
// not a guarantee — it is a habit the next contributor can break, and it is
// bypassed entirely by PocketBase's own record API, by a migration, by a
// script and by a direct SQL statement. A trigger is enforced by the
// database itself, which is the only place the property can actually hold.
//
// The triggers are created with `CREATE TRIGGER IF NOT EXISTS`, so the step
// is idempotent across a fresh install and an existing instance.
//
// SQLite's `RAISE(ABORT, …)` rolls the statement back and surfaces the
// message, which is what an operator sees when something tries to rewrite
// history.
func installImmutabilityTriggers(app core.App, physical string) error {
	statements := []string{
		`CREATE TRIGGER IF NOT EXISTS trg_` + physical + `_no_update
		 BEFORE UPDATE ON ` + physical + `
		 BEGIN
		   SELECT RAISE(ABORT, 'ledger: transactions are immutable; write a reversal entry instead');
		 END`,
		`CREATE TRIGGER IF NOT EXISTS trg_` + physical + `_no_delete
		 BEFORE DELETE ON ` + physical + `
		 BEGIN
		   SELECT RAISE(ABORT, 'ledger: transactions are immutable; write a reversal entry instead');
		 END`,
	}

	for _, statement := range statements {
		if _, err := app.DB().NewQuery(statement).Execute(); err != nil {
			return errors.Wrapf(err, "ledger: could not install the immutability trigger on %q", physical)
		}
	}

	return nil
}

// seedSystemAccounts creates the forum's own accounts.
//
// They are the counterparties of every settlement, so they must exist
// before the first one runs. The step is idempotent (a code that already
// resolves is left alone), and it is also called lazily by `systemAccount`
// so an instance whose migration ran before the plugin was enabled still
// works.
func seedSystemAccounts(app core.App, physical string) error {
	for _, code := range []string{
		AccountRewardPool, AccountCompensation,
		AccountLiability, AccountPenalty,
	} {
		if _, err := ensureSystemAccount(app, physical, code); err != nil {
			return err
		}
	}

	return nil
}

// seedDefaultRules writes the default rule template.
//
// The amounts are deliberately modest and the anti-brush limits
// deliberately tight: an operator who wants a generous economy raises them
// in the admin, and an operator who wants a conservative one does not have
// to lower every single one first.
//
// Every default rule is DISABLED except the three participation rewards
// (register, create discussion, create post). A plugin that silently began
// awarding points on a forum that never asked for them would be a surprise
// with a financial consequence, so the penalties and the rarer rewards
// require an explicit switch.
func seedDefaultRules(app core.App, physical string) error {
	defaults := []struct {
		action           string
		amount           int64
		dailyLimit       int
		cooldownSeconds  int
		dailyAmountLimit int64
		enabled          bool
		remark           string
	}{
		{ActionRegister, 100, 1, 0, 100, true, "One-off reward for joining the forum."},
		{ActionDailySignIn, 5, 1, 0, 5, false, "Daily sign-in reward."},
		{ActionCreateDiscussion, 10, 5, 300, 50, true, "Reward for starting a discussion."},
		{ActionCreatePost, 2, 20, 60, 40, true, "Reward for writing a reply."},
		{ActionPostLiked, 2, 50, 0, 100, false, "Reward for the author of a liked post."},
		{ActionPostFeatured, 20, 5, 0, 100, false, "Reward for the author of a featured post."},
		{ActionPostPinned, 15, 5, 0, 75, false, "Reward for the author of a pinned discussion."},
		{ActionPostDeleted, 5, 0, 0, 0, false, "Deduction for a deleted post."},
		{ActionViolation, 20, 0, 0, 0, false, "Deduction for a rule violation."},
		{ActionReportValid, 5, 10, 0, 50, false, "Reward for a report that was upheld."},
		{ActionReportInvalid, 2, 10, 0, 20, false, "Deduction for a report that was rejected."},
	}

	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return errors.Wrapf(err, "ledger: the %q collection is missing", physical)
	}

	for _, rule := range defaults {
		existing, err := app.FindFirstRecordByFilter(collection, "action_type = {:action}",
			map[string]any{"action": rule.action})
		if err == nil && existing != nil {
			// An operator's saved rule is never overwritten: the seed
			// describes a fresh install, and an instance that has been
			// configured must keep its configuration.
			continue
		}

		record := core.NewRecord(collection)
		record.Set("action_type", rule.action)
		record.Set("enabled", rule.enabled)
		record.Set("amount", rule.amount)
		record.Set("daily_limit", rule.dailyLimit)
		record.Set("cooldown_seconds", rule.cooldownSeconds)
		record.Set("daily_amount_limit", rule.dailyAmountLimit)
		record.Set("excluded_groups", []string{})
		record.Set("remark", rule.remark)

		if err := app.Save(record); err != nil {
			return errors.Wrapf(err, "ledger: could not seed the %q rule", rule.action)
		}
	}

	return nil
}

// seedDefaultLevels writes the default level ladder.
//
// The thresholds are cumulative EARNED points, not held points, so
// spending never demotes a member.
func seedDefaultLevels(app core.App, physical string) error {
	defaults := []struct {
		level     int
		name      string
		threshold int64
		color     string
		icon      string
	}{
		{1, "Newcomer", 0, "#8a8a8a", "fas fa-seedling"},
		{2, "Member", 100, "#4a90d9", "fas fa-user"},
		{3, "Regular", 500, "#34a853", "fas fa-user-check"},
		{4, "Veteran", 2000, "#fbbc05", "fas fa-award"},
		{5, "Legend", 10000, "#ea4335", "fas fa-crown"},
	}

	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return errors.Wrapf(err, "ledger: the %q collection is missing", physical)
	}

	for _, level := range defaults {
		existing, err := app.FindFirstRecordByFilter(collection, "level = {:level}",
			map[string]any{"level": level.level})
		if err == nil && existing != nil {
			continue
		}

		record := core.NewRecord(collection)
		record.Set("level", level.level)
		record.Set("name", level.name)
		record.Set("threshold", level.threshold)
		record.Set("privileges", []string{})
		record.Set("color", level.color)
		record.Set("icon", level.icon)

		if err := app.Save(record); err != nil {
			return errors.Wrapf(err, "ledger: could not seed the level %d", level.level)
		}
	}

	return nil
}

// markOwned stamps the forum's ownership marker on a plugin collection.
//
// The marker is what the module's collision pre-flight reads to tell "the
// forum created this" from "the host happens to own a collection with this
// name", so a plugin collection without it is a collection the next boot
// may refuse to run against.
func markOwned(app core.App, physical string) error {
	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return errors.Wrapf(err, "ledger: the %q collection is missing", physical)
	}

	return repository.MarkOwned(app, collection)
}
