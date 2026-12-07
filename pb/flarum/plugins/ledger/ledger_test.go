package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"

	// The blank import registers PocketBase's own init migration, which
	// creates the base tables (including the `users` auth collection).
	_ "github.com/pocketbase/pocketbase/migrations"
	// The host's migrations are what add `username` to the shared users
	// collection the forum reads as its account source.
	_ "github.com/incurl/riff/pb/migrations"
)

// newTestPlugin boots an app, runs the plugin's migrations and returns the
// plugin with its engine bound.
//
// The migrations are run through the plugin's OWN extenders rather than
// through the module, so a test pins the schema this package declares and
// does not depend on the forum's boot order.
func newTestPlugin(t *testing.T) (*Plugin, core.App) {
	t.Helper()

	app := core.NewBaseApp(core.BaseAppConfig{
		DataDir:       t.TempDir(),
		EncryptionEnv: "pb_ledger_test",
	})
	testutil.CloseApp(t, app)
	require.NoError(t, app.Bootstrap(), "Bootstrap should succeed")
	testutil.DisableLogPersistence(app)
	require.NoError(t, app.RunAllMigrations(), "RunAllMigrations should succeed")

	p := New()
	ext := plugin.NewExtenders()
	ext.Registry = repository.NewRegistry(repository.DefaultPrefix)
	ext.Logger = nil

	require.NoError(t, p.Register(context.Background(), ext))

	for _, migration := range ext.Migrations() {
		require.NoError(t, migration.Up(context.Background(), app), migration.Name)
	}

	p.Bind(app, func(_ core.App, _ string) ([]string, error) { return nil, nil })

	return p, app
}

// testUser creates a `users` record and returns its id.
func testUser(t *testing.T, app core.App, username string) string {
	t.Helper()

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	record := core.NewRecord(users)
	record.Set("email", username+"@example.com")
	record.Set("username", username)
	record.Set("password", "password12345")
	require.NoError(t, app.Save(record))

	return record.Id
}

// credit moves points from the reward pool into a member's account.
func credit(t *testing.T, p *Plugin, app core.App, userID string, amount int64, key string) PostResult {
	t.Helper()

	userAccount, err := ensureUserAccount(app, p.engine.accounts, userID, AccountUser)
	require.NoError(t, err)
	pool, err := ensureSystemAccount(app, p.engine.accounts, AccountRewardPool)
	require.NoError(t, err)

	result, err := p.engine.Post(context.Background(), app, PostRequest{
		IdempotencyKey: key,
		EventID:        "test:" + key,
		From:           pool.Id,
		To:             userAccount.Id,
		Amount:         amount,
		ActionType:     ActionAdminAdjust,
		OperatorType:   OperatorSystem,
		Remark:         "test credit",
	})
	require.NoError(t, err)

	return result
}

// TestPost_TheDoubleEntryInvariantHolds pins the property the whole plugin
// exists for: value is MOVED, never created, so the sum over every account
// is constant across a settlement.
func TestPost_TheDoubleEntryInvariantHolds(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	before, err := p.engine.platformTotal(app)
	require.NoError(t, err)
	require.Equal(t, int64(0), before.Sum, "a fresh instance has issued no points")

	credit(t, p, app, user, 100, "k1")

	after, err := p.engine.platformTotal(app)
	require.NoError(t, err)

	// The pool went to -100 and the member to +100; the SUM is unchanged.
	require.Equal(t, before.Sum, after.Sum,
		"a settlement must move value, never create it")
	require.Equal(t, 1, after.Transactions)
}

// TestPost_TheBalanceIsTheLedgerNotTheCache pins that the authoritative
// balance is the sum of the immutable rows.
func TestPost_TheBalanceIsTheLedgerNotTheCache(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 40, "k1")
	credit(t, p, app, user, 60, "k2")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(100), summary.Balance)
	require.Equal(t, int64(100), summary.TotalIn)
	require.Equal(t, int64(0), summary.TotalOut)
}

// TestPost_TheSameIdempotencyKeySettlesOnce is the anti-duplicate guarantee:
// a retried request must not issue points twice.
func TestPost_TheSameIdempotencyKeySettlesOnce(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	first := credit(t, p, app, user, 50, "same-key")
	require.False(t, first.Duplicate)

	second := credit(t, p, app, user, 50, "same-key")
	require.True(t, second.Duplicate, "a repeated key must be reported as a duplicate")
	require.Equal(t, first.TransactionID, second.TransactionID,
		"a duplicate must return the ORIGINAL transaction")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(50), summary.Balance, "a duplicate must not issue points twice")
}

// TestPost_AMemberCannotTransferToAnotherMember is the compliance boundary,
// enforced where value moves rather than at a route.
func TestPost_AMemberCannotTransferToAnotherMember(t *testing.T) {
	p, app := newTestPlugin(t)
	alice := testUser(t, app, "alice")
	bob := testUser(t, app, "bob")

	credit(t, p, app, alice, 100, "k1")

	aliceAccount, err := ensureUserAccount(app, p.engine.accounts, alice, AccountUser)
	require.NoError(t, err)
	bobAccount, err := ensureUserAccount(app, p.engine.accounts, bob, AccountUser)
	require.NoError(t, err)

	_, err = p.engine.Post(context.Background(), app, PostRequest{
		IdempotencyKey: "transfer",
		EventID:        "transfer",
		From:           aliceAccount.Id,
		To:             bobAccount.Id,
		Amount:         10,
		ActionType:     ActionAdminAdjust,
		OperatorType:   OperatorUser,
	})
	require.ErrorIs(t, err, ErrUserToUserTransfer,
		"points must not be transferable between members")

	summary, err := p.engine.Summary(app, alice)
	require.NoError(t, err)
	require.Equal(t, int64(100), summary.Balance, "a refused transfer moves nothing")
}

// TestPost_ADebitBeyondTheBalanceIsRefused pins that a member cannot spend
// value they do not hold — and that the refusal is the LEDGER's answer, not
// the cache's.
func TestPost_ADebitBeyondTheBalanceIsRefused(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 30, "k1")

	userAccount, err := ensureUserAccount(app, p.engine.accounts, user, AccountUser)
	require.NoError(t, err)
	penalty, err := ensureSystemAccount(app, p.engine.accounts, AccountPenalty)
	require.NoError(t, err)

	_, err = p.engine.Post(context.Background(), app, PostRequest{
		IdempotencyKey: "overdraft",
		EventID:        "overdraft",
		From:           userAccount.Id,
		To:             penalty.Id,
		Amount:         31,
		ActionType:     ActionViolation,
		OperatorType:   OperatorSystem,
	})
	require.ErrorIs(t, err, ErrInsufficientFunds)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(30), summary.Balance, "a refused debit moves nothing")
}

// TestPost_TheCacheIsCorrectedToTheLedgerWhenItDrifts pins the
// reconciliation's whole purpose: the LEDGER wins, and the correction is
// audited.
func TestPost_TheCacheIsCorrectedToTheLedgerWhenItDrifts(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	// Corrupt the CACHE behind the ledger's back, the way a bug or a hand
	// edit would.
	accountID, err := p.engine.userAccountID(app, user)
	require.NoError(t, err)
	collection, err := app.FindCollectionByNameOrId(p.engine.accounts)
	require.NoError(t, err)
	record, err := app.FindRecordById(collection, accountID)
	require.NoError(t, err)
	record.Set("balance", 999999)
	require.NoError(t, app.Save(record))

	report, err := p.engine.ReconcileBalances(context.Background(), app, true)
	require.NoError(t, err)
	require.Len(t, report.Discrepancies, 1, "the drift must be detected")
	require.Equal(t, int64(999999), report.Discrepancies[0].Cached)
	require.Equal(t, int64(100), report.Discrepancies[0].Ledger)
	require.Equal(t, 1, report.Corrected)

	// The cache now agrees with the ledger.
	balance, err := p.engine.accountBalanceCached(app, accountID)
	require.NoError(t, err)
	require.Equal(t, int64(100), balance)

	// And the correction is in the audit trail.
	entries, _, err := p.engine.ListAudit(app, AuditReconcile, "", 10, 0)
	require.NoError(t, err)
	require.Len(t, entries, 1, "a correction must be audited")
}

// TestPost_ADryRunReportsWithoutCorrecting pins the operator's preview.
func TestPost_ADryRunReportsWithoutCorrecting(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	accountID, err := p.engine.userAccountID(app, user)
	require.NoError(t, err)
	collection, err := app.FindCollectionByNameOrId(p.engine.accounts)
	require.NoError(t, err)
	record, err := app.FindRecordById(collection, accountID)
	require.NoError(t, err)
	record.Set("balance", 5)
	require.NoError(t, app.Save(record))

	report, err := p.engine.ReconcileBalances(context.Background(), app, false)
	require.NoError(t, err)
	require.Len(t, report.Discrepancies, 1)
	require.Equal(t, 0, report.Corrected, "a dry run must not write")

	balance, err := p.engine.accountBalanceCached(app, accountID)
	require.NoError(t, err)
	require.Equal(t, int64(5), balance, "a dry run leaves the cache alone")
}

// TestLedger_TheTransactionsAreImmutable is the audit-trail guarantee,
// enforced by the DATABASE rather than by the absence of a Go code path.
func TestLedger_TheTransactionsAreImmutable(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	result := credit(t, p, app, user, 100, "k1")

	collection, err := app.FindCollectionByNameOrId(p.engine.transactions)
	require.NoError(t, err)
	record, err := app.FindRecordById(collection, result.TransactionID)
	require.NoError(t, err)

	record.Set("amount", 1000000)
	err = app.Save(record)
	require.Error(t, err, "an UPDATE on the ledger must be refused")
	require.Contains(t, err.Error(), "immutable")

	err = app.Delete(record)
	require.Error(t, err, "a DELETE on the ledger must be refused")
	require.Contains(t, err.Error(), "immutable")

	// The row is untouched.
	reloaded, err := app.FindRecordById(collection, result.TransactionID)
	require.NoError(t, err)
	require.Equal(t, 100, reloaded.GetInt("amount"))
}

// TestReverse_OffsetsWithoutTouchingTheOriginal pins the only correction
// the ledger permits.
func TestReverse_OffsetsWithoutTouchingTheOriginal(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	original := credit(t, p, app, user, 100, "k1")

	reversal, err := p.engine.Reverse(context.Background(), app, original.TransactionID,
		"admin", OperatorAdmin, "issued by mistake")
	require.NoError(t, err)
	require.False(t, reversal.Duplicate)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(0), summary.Balance, "the reversal must offset the original")

	// The ORIGINAL row still says 100 — it was never modified.
	collection, err := app.FindCollectionByNameOrId(p.engine.transactions)
	require.NoError(t, err)
	row, err := app.FindRecordById(collection, original.TransactionID)
	require.NoError(t, err)
	require.Equal(t, 100, row.GetInt("amount"))

	// Reversing twice cannot double-refund.
	again, err := p.engine.Reverse(context.Background(), app, original.TransactionID,
		"admin", OperatorAdmin, "again")
	require.NoError(t, err)
	require.True(t, again.Duplicate, "a second reversal must be a duplicate")

	summary, err = p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(0), summary.Balance)
}

// TestReverse_RequiresAReason pins that a correction cannot be unexplained.
func TestReverse_RequiresAReason(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	original := credit(t, p, app, user, 100, "k1")

	_, err := p.engine.Reverse(context.Background(), app, original.TransactionID, "admin", OperatorAdmin, "  ")
	require.Error(t, err, "a reversal without a reason must be refused")
}

// TestFreeze_TheHoldMovesValueIntoEscrow pins that a freeze is a real
// double-entry movement, so held value is neither created nor destroyed.
func TestFreeze_TheHoldMovesValueIntoEscrow(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	before, err := p.engine.platformTotal(app)
	require.NoError(t, err)

	freeze, duplicate, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID:         user,
		Amount:         40,
		BusinessOrder:  "order-1",
		Privilege:      PrivilegeCustomTitle,
		IdempotencyKey: "freeze-1",
	})
	require.NoError(t, err)
	require.False(t, duplicate)
	require.Equal(t, FreezeFrozen, freeze.Status)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(60), summary.Balance, "the held value leaves the point account")
	require.Equal(t, int64(40), summary.Frozen, "and arrives in escrow")

	after, err := p.engine.platformTotal(app)
	require.NoError(t, err)
	require.Equal(t, before.Sum, after.Sum, "a freeze must not change the total supply")
}

// TestFreeze_CommitMovesEscrowToLiability pins phase two on success.
func TestFreeze_CommitMovesEscrowToLiability(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	freeze, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID:         user,
		Amount:         40,
		BusinessOrder:  "order-1",
		IdempotencyKey: "freeze-1",
	})
	require.NoError(t, err)

	committed, _, err := p.engine.Commit(context.Background(), app, freeze.FreezeSN, "admin", OperatorAdmin, "granted")
	require.NoError(t, err)
	require.Equal(t, FreezeCommitted, committed.Status)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(60), summary.Balance)
	require.Equal(t, int64(0), summary.Frozen, "a commit empties the escrow")
	require.Equal(t, int64(40), summary.TotalOut)
}

// TestFreeze_UnfreezeReturnsTheValue pins phase two on failure: the member
// is made whole.
func TestFreeze_UnfreezeReturnsTheValue(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	freeze, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID:         user,
		Amount:         40,
		BusinessOrder:  "order-1",
		IdempotencyKey: "freeze-1",
	})
	require.NoError(t, err)

	released, _, err := p.engine.Unfreeze(context.Background(), app, freeze.FreezeSN, "", OperatorSystem, "failed")
	require.NoError(t, err)
	require.Equal(t, FreezeUnfrozen, released.Status)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(100), summary.Balance, "the member is made whole")
	require.Equal(t, int64(0), summary.Frozen)
}

// TestFreeze_AHoldSettlesOnlyOnce pins that a hold cannot be spent twice.
func TestFreeze_AHoldSettlesOnlyOnce(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	freeze, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID:         user,
		Amount:         40,
		BusinessOrder:  "order-1",
		IdempotencyKey: "freeze-1",
	})
	require.NoError(t, err)

	_, _, err = p.engine.Commit(context.Background(), app, freeze.FreezeSN, "admin", OperatorAdmin, "granted")
	require.NoError(t, err)

	_, _, err = p.engine.Unfreeze(context.Background(), app, freeze.FreezeSN, "admin", OperatorAdmin, "changed my mind")
	require.Error(t, err, "a settled hold must not settle again")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(60), summary.Balance)
}

// TestFreeze_ARetriedFreezeHoldsOnce pins that a retry does not hold twice.
func TestFreeze_ARetriedFreezeHoldsOnce(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	req := FreezeRequest{
		UserID:         user,
		Amount:         40,
		BusinessOrder:  "order-1",
		IdempotencyKey: "freeze-1",
	}

	first, duplicate, err := p.engine.Freeze(context.Background(), app, req)
	require.NoError(t, err)
	require.False(t, duplicate)

	second, duplicate, err := p.engine.Freeze(context.Background(), app, req)
	require.NoError(t, err)
	require.True(t, duplicate)
	require.Equal(t, first.FreezeSN, second.FreezeSN)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(60), summary.Balance, "a retried freeze must not hold twice")
}

// TestFreeze_ACannotFreezeMoreThanTheBalance pins the spend guard.
func TestFreeze_ACannotFreezeMoreThanTheBalance(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 10, "k1")

	_, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID:         user,
		Amount:         11,
		BusinessOrder:  "order-1",
		IdempotencyKey: "freeze-1",
	})
	require.ErrorIs(t, err, ErrInsufficientFunds)
}

// TestReleaseExpired_ReturnsALapsedHold pins the safety net that stops a
// stuck redemption from stranding a member's points.
func TestReleaseExpired_ReturnsALapsedHold(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 100, "k1")

	past := time.Now().Add(-time.Hour)
	_, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID:         user,
		Amount:         40,
		BusinessOrder:  "order-1",
		IdempotencyKey: "freeze-1",
		TTL:            time.Minute,
		Now:            past,
	})
	require.NoError(t, err)

	released, err := p.engine.ReleaseExpired(context.Background(), app, time.Now(), 100)
	require.NoError(t, err)
	require.Equal(t, 1, released)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(100), summary.Balance, "the lapsed hold is returned")

	// The sweep is idempotent.
	again, err := p.engine.ReleaseExpired(context.Background(), app, time.Now(), 100)
	require.NoError(t, err)
	require.Equal(t, 0, again)
}

// TestRedeem_TheWholeWorkflowCommitsAndGrants pins the happy path.
func TestRedeem_TheWholeWorkflowCommitsAndGrants(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	cost := defaultCostFor(PrivilegeCustomTitle)
	credit(t, p, app, user, cost+50, "k1")

	result, err := p.engine.Redeem(context.Background(), app, RedeemRequest{
		UserID:         user,
		Privilege:      PrivilegeCustomTitle,
		Value:          "the Magnificent",
		IdempotencyKey: "redeem-1",
	})
	require.NoError(t, err)
	require.False(t, result.Duplicate)
	require.Equal(t, FreezeCommitted, result.Freeze.Status)
	require.NotEmpty(t, result.EntitlementID)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(50), summary.Balance, "the price is spent")
	require.Equal(t, int64(0), summary.Frozen, "the escrow is emptied")

	has, err := p.engine.HasEntitlement(app, user, PrivilegeCustomTitle, time.Now())
	require.NoError(t, err)
	require.True(t, has, "the privilege must be granted")
}

// TestRedeem_ARetriedRedemptionChargesOnce pins the idempotency of the
// whole workflow.
func TestRedeem_ARetriedRedemptionChargesOnce(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	cost := defaultCostFor(PrivilegeSignature)
	credit(t, p, app, user, cost+10, "k1")

	req := RedeemRequest{
		UserID:         user,
		Privilege:      PrivilegeSignature,
		IdempotencyKey: "redeem-1",
	}

	first, err := p.engine.Redeem(context.Background(), app, req)
	require.NoError(t, err)
	require.False(t, first.Duplicate)

	second, err := p.engine.Redeem(context.Background(), app, req)
	require.NoError(t, err)
	require.True(t, second.Duplicate, "a retried redemption must not charge twice")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(10), summary.Balance, "charged exactly once")
}

// TestRedeem_AnUnaffordablePrivilegeIsRefused pins the spend guard.
func TestRedeem_AnUnaffordablePrivilegeIsRefused(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 1, "k1")

	_, err := p.engine.Redeem(context.Background(), app, RedeemRequest{
		UserID:         user,
		Privilege:      PrivilegeSpecialGroup,
		IdempotencyKey: "redeem-1",
	})
	require.ErrorIs(t, err, ErrInsufficientFunds)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(1), summary.Balance, "a refused redemption moves nothing")
	require.Equal(t, int64(0), summary.Frozen, "and holds nothing")
}

// TestRedeem_AnUnknownPrivilegeIsRefused pins that the catalogue is the
// authority, not the request.
func TestRedeem_AnUnknownPrivilegeIsRefused(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 10000, "k1")

	_, err := p.engine.Redeem(context.Background(), app, RedeemRequest{
		UserID:         user,
		Privilege:      "become_admin",
		IdempotencyKey: "redeem-1",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not a privilege this forum offers")
}

// TestAdjust_AnAdjustmentIsAuditedAndIdempotent pins the administrator's
// manual operation.
func TestAdjust_AnAdjustmentIsAuditedAndIdempotent(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	result, err := p.engine.Adjust(context.Background(), app, AdjustRequest{
		UserID:         user,
		Amount:         250,
		Remark:         "compensation for the outage",
		OperatorID:     "admin-1",
		OperatorName:   "Admin",
		IdempotencyKey: "adjust-1",
	})
	require.NoError(t, err)
	require.False(t, result.Duplicate)
	require.NotEmpty(t, result.AuditID)

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(250), summary.Balance)

	entries, _, err := p.engine.ListAudit(app, AuditAdjust, user, 10, 0)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "compensation for the outage", entries[0].Remark)

	// A retry is one adjustment.
	again, err := p.engine.Adjust(context.Background(), app, AdjustRequest{
		UserID:         user,
		Amount:         250,
		Remark:         "compensation for the outage",
		OperatorID:     "admin-1",
		IdempotencyKey: "adjust-1",
	})
	require.NoError(t, err)
	require.True(t, again.Duplicate)

	summary, err = p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(250), summary.Balance)
}

// TestAdjust_RequiresAReason pins the audit requirement.
func TestAdjust_RequiresAReason(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.Adjust(context.Background(), app, AdjustRequest{
		UserID:         user,
		Amount:         100,
		Remark:         "   ",
		OperatorID:     "admin-1",
		IdempotencyKey: "adjust-1",
	})
	require.ErrorIs(t, err, ErrRemarkRequired)
}

// TestAdjust_ADeductionBeyondTheBalanceIsRefused pins that a member cannot
// be driven negative.
func TestAdjust_ADeductionBeyondTheBalanceIsRefused(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 10, "k1")

	_, err := p.engine.Adjust(context.Background(), app, AdjustRequest{
		UserID:         user,
		Amount:         11,
		Deduct:         true,
		Remark:         "penalty",
		OperatorID:     "admin-1",
		IdempotencyKey: "adjust-1",
	})
	require.ErrorIs(t, err, ErrInsufficientFunds)
}

// TestBatchAdjust_ReportsWhatItCouldNotDo pins that a batch does not
// silently skip a member.
func TestBatchAdjust_ReportsWhatItCouldNotDo(t *testing.T) {
	p, app := newTestPlugin(t)
	alice := testUser(t, app, "alice")
	bob := testUser(t, app, "bob")

	credit(t, p, app, alice, 100, "k1")

	result, err := p.engine.BatchAdjust(context.Background(), app, BatchAdjustRequest{
		UserIDs:      []string{alice, bob},
		Amount:       50,
		Deduct:       true,
		Remark:       "seasonal penalty",
		OperatorID:   "admin-1",
		OperatorName: "Admin",
		BatchKey:     "batch-1",
	})
	require.NoError(t, err)
	require.Equal(t, 1, result.Adjusted, "alice holds enough")
	require.Len(t, result.Failed, 1, "bob does not, and that must be reported")
	require.Equal(t, bob, result.Failed[0].UserID)

	summary, err := p.engine.Summary(app, alice)
	require.NoError(t, err)
	require.Equal(t, int64(50), summary.Balance)

	bobSummary, err := p.engine.Summary(app, bob)
	require.NoError(t, err)
	require.Equal(t, int64(0), bobSummary.Balance, "bob was not driven negative")
}

// TestLevel_SpendingDoesNotDemote pins that the level is derived from what
// was EARNED, not what is held.
func TestLevel_SpendingDoesNotDemote(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 600, "k1")

	progress, summary, err := p.engine.MemberLevel(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(600), progress.Points)
	require.Equal(t, 3, progress.Current.Number, "600 earned points is level 3")
	require.Equal(t, int64(600), summary.Balance)

	// Spend most of it.
	_, err = p.engine.Adjust(context.Background(), app, AdjustRequest{
		UserID:         user,
		Amount:         550,
		Deduct:         true,
		Remark:         "spent",
		OperatorID:     "admin-1",
		IdempotencyKey: "spend",
	})
	require.NoError(t, err)

	progress, summary, err = p.engine.MemberLevel(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(50), summary.Balance, "the balance fell")
	require.Equal(t, int64(600), progress.Points, "but the earned total did not")
	require.Equal(t, 3, progress.Current.Number, "so the level did not drop")
}

// TestRule_TheDailyCountLimitStopsAFarm pins the anti-brush cap.
func TestRule_TheDailyCountLimitStopsAFarm(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType: ActionCreatePost,
		Enabled:    true,
		Amount:     10,
		DailyLimit: 2,
	})
	require.NoError(t, err)

	now := time.Now()

	first, result, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-1", "post-1", nil, now)
	require.NoError(t, err)
	require.True(t, first.Allowed)
	require.Equal(t, int64(10), result.ToBalance)

	second, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-2", "post-2", nil, now)
	require.NoError(t, err)
	require.True(t, second.Allowed)

	third, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-3", "post-3", nil, now)
	require.NoError(t, err)
	require.False(t, third.Allowed, "the third settlement must be refused")
	require.Contains(t, third.Reason, "daily limit")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(20), summary.Balance)
}

// TestRule_TheCooldownStopsARapidFarm pins the interval control.
func TestRule_TheCooldownStopsARapidFarm(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType:      ActionCreatePost,
		Enabled:         true,
		Amount:          10,
		CooldownSeconds: 3600,
	})
	require.NoError(t, err)

	now := time.Now()

	first, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-1", "post-1", nil, now)
	require.NoError(t, err)
	require.True(t, first.Allowed)

	second, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-2", "post-2", nil, now.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, second.Allowed, "the cooldown must refuse a settlement inside it")
	require.Contains(t, second.Reason, "cooldown")

	third, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-3", "post-3", nil, now.Add(2*time.Hour))
	require.NoError(t, err)
	require.True(t, third.Allowed, "and allow one after it")
}

// TestRule_TheDailyAmountLimitPaysAPartialSettlement pins that a member at
// the edge of a limit is paid what is left, not refused entirely.
func TestRule_TheDailyAmountLimitPaysAPartialSettlement(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType:       ActionCreatePost,
		Enabled:          true,
		Amount:           10,
		DailyAmountLimit: 15,
	})
	require.NoError(t, err)

	now := time.Now()

	_, _, err = p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-1", "post-1", nil, now)
	require.NoError(t, err)

	decision, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-2", "post-2", nil, now)
	require.NoError(t, err)
	require.True(t, decision.Allowed, "there is still room")
	require.Equal(t, int64(5), decision.Amount, "so the member is paid what is left")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(15), summary.Balance)

	third, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-3", "post-3", nil, now)
	require.NoError(t, err)
	require.False(t, third.Allowed)
}

// TestRule_ADisabledRuleSettlesNothing pins the operator's off switch.
func TestRule_ADisabledRuleSettlesNothing(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType: ActionCreatePost,
		Enabled:    false,
		Amount:     10,
	})
	require.NoError(t, err)

	decision, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-1", "post-1", nil, time.Now())
	require.NoError(t, err)
	require.False(t, decision.Allowed)
	require.Contains(t, decision.Reason, "disabled")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(0), summary.Balance)
}

// TestRule_AnExcludedGroupIsNotRewarded pins the group exclusion.
func TestRule_AnExcludedGroupIsNotRewarded(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType:     ActionCreatePost,
		Enabled:        true,
		Amount:         10,
		ExcludedGroups: []string{"group-mods"},
	})
	require.NoError(t, err)

	decision, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user,
		"post-1", "post-1", []string{"group-mods"}, time.Now())
	require.NoError(t, err)
	require.False(t, decision.Allowed, "an excluded group must not be rewarded")
	require.Contains(t, decision.Reason, "excluded")
}

// TestRule_TheSameEventSettlesOnce pins that a double-dispatched event
// cannot earn twice.
func TestRule_TheSameEventSettlesOnce(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType: ActionCreatePost,
		Enabled:    true,
		Amount:     10,
	})
	require.NoError(t, err)

	now := time.Now()

	_, first, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-1", "post-1", nil, now)
	require.NoError(t, err)
	require.False(t, first.Duplicate)

	_, second, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user, "post-1", "post-1", nil, now)
	require.NoError(t, err)
	require.True(t, second.Duplicate, "the same event must settle once")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(10), summary.Balance)
}

// TestRule_ADeductionTheMemberCannotCoverIsARefusalNotAFailure pins that a
// penalty rule does not 500 when the member is broke.
func TestRule_ADeductionTheMemberCannotCoverIsARefusalNotAFailure(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	_, err := p.engine.SaveRule(app, Rule{
		ActionType: ActionViolation,
		Enabled:    true,
		Amount:     100,
	})
	require.NoError(t, err)

	decision, _, err := p.engine.Settle(context.Background(), app, ActionViolation, user,
		"violation-1", "violation-1", nil, time.Now())
	require.NoError(t, err, "an unaffordable deduction is a refusal, not an error")
	require.False(t, decision.Allowed)
	require.Contains(t, decision.Reason, "does not hold enough")
}

// TestHistory_PagesNewestFirst pins the member's ledger view.
func TestHistory_PagesNewestFirst(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	credit(t, p, app, user, 10, "k1")
	credit(t, p, app, user, 20, "k2")
	credit(t, p, app, user, 30, "k3")

	accountID, err := p.engine.userAccountID(app, user)
	require.NoError(t, err)

	entries, total, err := p.engine.ListEntries(app, accountID, "", 2, 0)
	require.NoError(t, err)
	require.Equal(t, 3, total)
	require.Len(t, entries, 2)
	require.Equal(t, int64(30), entries[0].Amount, "newest first")
	require.Equal(t, EntryCredit, entries[0].Direction, "a reward is a credit")

	page2, _, err := p.engine.ListEntries(app, accountID, "", 2, 2)
	require.NoError(t, err)
	require.Len(t, page2, 1)
	require.Equal(t, int64(10), page2[0].Amount)
}

// TestPlatformTotal_TheSupplyIsConstantAcrossManySettlements is the
// double-entry property measured over a realistic sequence.
func TestPlatformTotal_TheSupplyIsConstantAcrossManySettlements(t *testing.T) {
	p, app := newTestPlugin(t)
	alice := testUser(t, app, "alice")
	bob := testUser(t, app, "bob")

	credit(t, p, app, alice, 1000, "k1")
	credit(t, p, app, bob, 500, "k2")

	baseline, err := p.engine.platformTotal(app)
	require.NoError(t, err)

	// Spend, deduct, freeze, unfreeze — every kind of movement.
	_, err = p.engine.Adjust(context.Background(), app, AdjustRequest{
		UserID: alice, Amount: 100, Deduct: true, Remark: "r",
		OperatorID: "admin", IdempotencyKey: "a1",
	})
	require.NoError(t, err)

	freeze, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID: alice, Amount: 50, BusinessOrder: "o1", IdempotencyKey: "f1",
	})
	require.NoError(t, err)

	_, _, err = p.engine.Commit(context.Background(), app, freeze.FreezeSN, "admin", OperatorAdmin, "granted")
	require.NoError(t, err)

	freeze2, _, err := p.engine.Freeze(context.Background(), app, FreezeRequest{
		UserID: bob, Amount: 30, BusinessOrder: "o2", IdempotencyKey: "f2",
	})
	require.NoError(t, err)

	_, _, err = p.engine.Unfreeze(context.Background(), app, freeze2.FreezeSN, "", OperatorSystem, "failed")
	require.NoError(t, err)

	final, err := p.engine.platformTotal(app)
	require.NoError(t, err)
	require.Equal(t, baseline.Sum, final.Sum,
		"the total supply must be unchanged by any combination of movements")
}

// TestRule_TheInstanceSwitchStopsEverySettlement pins the operator's
// instance-wide off switch: it must beat a rule that is individually
// enabled, or "the ledger is off" would still pay out.
func TestRule_TheInstanceSwitchStopsEverySettlement(t *testing.T) {
	p, app := newTestPlugin(t)
	user := testUser(t, app, "alice")

	// The switch lives in the forum's settings table, which the forum
	// module owns; this package's test app does not mount the module, so
	// the table is created here.
	createForumSettings(t, app)

	_, err := p.engine.SaveRule(app, Rule{
		ActionType: ActionCreatePost,
		Enabled:    true,
		Amount:     10,
	})
	require.NoError(t, err)

	require.NoError(t, writeForumSetting(app, SettingLedgerEnabled, "0"))

	decision, _, err := p.engine.Settle(context.Background(), app, ActionCreatePost, user,
		"post-1", "post-1", nil, time.Now())
	require.NoError(t, err)
	require.False(t, decision.Allowed, "the instance switch must stop every settlement")
	require.Contains(t, decision.Reason, "switched off")

	summary, err := p.engine.Summary(app, user)
	require.NoError(t, err)
	require.Equal(t, int64(0), summary.Balance)

	// And switching it back on lets the rule settle again.
	require.NoError(t, writeForumSetting(app, SettingLedgerEnabled, "1"))

	decision, _, err = p.engine.Settle(context.Background(), app, ActionCreatePost, user,
		"post-2", "post-2", nil, time.Now())
	require.NoError(t, err)
	require.True(t, decision.Allowed)
}

// createForumSettings creates the forum's settings collection.
//
// The ledger reads its instance-wide switch and stores its platform-total
// baseline there, and that table belongs to the forum MODULE — a test that
// mounts only this plugin has to provide it.
func createForumSettings(t *testing.T, app core.App) {
	t.Helper()

	if _, err := app.FindCollectionByNameOrId("forum_settings"); err == nil {
		return
	}

	collection := core.NewBaseCollection("forum_settings")
	collection.Fields.Add(&core.TextField{Name: "key", Required: true, Max: 191})
	collection.Fields.Add(&core.JSONField{Name: "value"})
	require.NoError(t, app.Save(collection))
}
