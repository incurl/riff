package ledger

// The vocabulary of the ledger.
//
// Every business action, account kind, operator kind and row status the
// plugin writes is named here, so a reader of a `ledger_transactions` row
// never has to guess what a string means, and a typo is a compile error
// rather than a silently unrecognised value.

// The action types a transaction carries.
//
// An action type names WHY value moved. It is stored on the transaction
// row permanently, so these strings are part of the on-disk contract:
// renaming one orphans the meaning of every historical row that carries
// it. Treat them as stable identifiers.
const (
	// ActionRegister rewards an account for joining the forum.
	ActionRegister = "register"
	// ActionDailySignIn rewards an account's daily sign-in.
	ActionDailySignIn = "daily_sign_in"
	// ActionCreateDiscussion rewards starting a discussion.
	ActionCreateDiscussion = "create_discussion"
	// ActionCreatePost rewards writing a reply.
	ActionCreatePost = "create_post"
	// ActionPostLiked rewards the AUTHOR of a liked post.
	ActionPostLiked = "post_liked"
	// ActionPostFeatured rewards the author of a featured post.
	ActionPostFeatured = "post_featured"
	// ActionPostPinned rewards the author of a pinned discussion.
	ActionPostPinned = "post_pinned"
	// ActionPostDeleted deducts points for a deleted post.
	ActionPostDeleted = "post_deleted"
	// ActionViolation deducts points for a rule violation.
	ActionViolation = "violation"
	// ActionReportValid rewards a report that was upheld.
	ActionReportValid = "report_valid"
	// ActionReportInvalid deducts points for a report that was rejected.
	ActionReportInvalid = "report_invalid"
	// ActionAdminAdjust is an administrator's manual increase or deduction.
	ActionAdminAdjust = "admin_adjust"
	// ActionRedeem spends points on a forum privilege.
	ActionRedeem = "redeem"
	// ActionRedeemRefund returns points when a redemption could not be
	// fulfilled after the freeze had been taken.
	ActionRedeemRefund = "redeem_refund"
	// ActionFreeze moves value into escrow (phase one of a redemption).
	ActionFreeze = "freeze"
	// ActionUnfreeze returns escrowed value to its owner.
	ActionUnfreeze = "unfreeze"
	// ActionFreezeCommit moves escrowed value to the liability account.
	ActionFreezeCommit = "freeze_commit"
	// ActionReverse is a reversal entry: the ONLY way a mistake is
	// corrected, because the ledger rows are immutable.
	ActionReverse = "reverse"
	// ActionExpire recycles points that passed their expiry.
	ActionExpire = "expire"
)

// The account kinds.
//
// An account kind decides what may be done with the account, and it is
// what enforces the compliance boundary: a USER account may only ever be
// the counterparty of a SYSTEM account, never of another USER account.
const (
	// AccountUser is one member's personal point account.
	AccountUser = "user"
	// AccountRewardPool is the forum's activity reward pool: the source
	// of every earned point.
	AccountRewardPool = "reward_pool"
	// AccountCompensation is the forum's operation compensation account:
	// the source of manual administrator adjustments.
	AccountCompensation = "compensation"
	// AccountLiability is the point redemption liability account: the sink
	// of every spent point.
	AccountLiability = "liability"
	// AccountPenalty is the penalty and deduction settlement account: the
	// sink of every deducted point.
	AccountPenalty = "penalty"
	// AccountEscrow holds value frozen during a two-phase redemption.
	//
	// It is a PER-USER account (one per member), not a single shared one,
	// because a shared escrow would make one member's frozen balance
	// indistinguishable from another's — and a commit could then spend
	// value frozen for somebody else.
	AccountEscrow = "escrow"
)

// The operator kinds a transaction records.
//
// They answer "who caused this", which is a different question from "whose
// account moved" and is what an auditor asks first.
const (
	// OperatorSystem is a rule-driven automatic settlement.
	OperatorSystem = "system"
	// OperatorAdmin is an administrator's manual operation.
	OperatorAdmin = "admin"
	// OperatorUser is a member's own action (a redemption).
	OperatorUser = "user"
)

// The transaction statuses.
const (
	// StatusPosted is a settled transaction that counts towards balances.
	StatusPosted = "posted"
	// StatusReversed marks a transaction that a LATER reversal entry
	// offsets.
	//
	// The row itself is NEVER modified — the ledger is immutable, and the
	// `status` column is written once, at insert time. The constant exists
	// so an auditor's query has a name for the distinction between "an
	// entry that stands" and "an entry that has been offset"; whether a
	// given row has been offset is answered by the presence of a reversal
	// row that names it, never by mutating it.
	StatusReversed = "reversed"
)

// The freeze record statuses.
//
// A freeze row IS mutable (unlike a transaction), because it records the
// progress of a two-phase operation: the phases are what the row exists to
// remember, and its final state is the audit trail.
const (
	// FreezeFrozen means the value is held in escrow and the privilege
	// has not been fulfilled yet.
	FreezeFrozen = "frozen"
	// FreezeCommitted means the privilege was fulfilled and the value
	// moved to the liability account.
	FreezeCommitted = "committed"
	// FreezeUnfrozen means the privilege was not fulfilled and the value
	// returned to its owner.
	FreezeUnfrozen = "unfrozen"
)

// The transaction directions, as a ledger entry records them.
//
// The ledger is double-entry: ONE transaction row carries a debit account
// and a credit account of equal amount, so the platform's total across
// every account never changes. A "debit" moves value OUT of the account and
// a "credit" moves value INTO it.
const (
	// EntryDebit is the leg that loses value.
	EntryDebit = "debit"
	// EntryCredit is the leg that gains value.
	EntryCredit = "credit"
)

// PointsPrecision is the number of decimal places a point amount carries.
//
// Points are INTEGERS, not floats: a fractional point would make the
// double-entry invariant depend on floating-point rounding, and a sum that
// is off by 0.0000001 is a reconciliation failure with no way to find it.
// Every amount in this package is an `int64` of whole points.
const PointsPrecision = 0

// MaxAmount is the largest single transaction the ledger accepts.
//
// It is a sanity bound, not a business limit: an amount above it is far
// more likely to be an integer overflow or a malformed request than a real
// settlement, and refusing it keeps every sum inside `int64`.
const MaxAmount int64 = 1_000_000_000_000

// The redemption privileges the forum offers.
//
// Each is fulfilled by the plugin itself (a column on the profile, or a
// group membership), so a redemption is atomic with its freeze: there is no
// external service that could succeed after the points were spent, or fail
// after they were taken.
const (
	// PrivilegePinDiscussion lets a member pin one of their own
	// discussions to the top of its list.
	PrivilegePinDiscussion = "pin_discussion"
	// PrivilegeCustomTitle activates a custom title shown next to the
	// member's name.
	PrivilegeCustomTitle = "custom_title"
	// PrivilegeSignature unlocks the signature field on the profile.
	PrivilegeSignature = "signature"
	// PrivilegeSpecialGroup grants membership in the forum's
	// "privileged" group for a period.
	PrivilegeSpecialGroup = "special_group"
)

// SettingLedgerEnabled is the instance-wide switch.
//
// It is read by the rule layer BEFORE any individual rule, so an operator
// who turns the ledger off stops every settlement at once without having to
// disable each rule. It is the control the admin portal's top toggle binds
// to, and it is declared because the plugin READS it.
const SettingLedgerEnabled = "riff-ledger.enabled"

// The JSON:API resource types the plugin's API answers with.
//
// **THEY ARE KEBAB-CASE, AND THE FRONTEND REGISTERS THE SAME STRINGS.** The
// store keys a resource by its EXACT type, so a mismatch is not a cosmetic
// problem: `app.store` refuses an unknown type with "Pushing object of type
// `x` not allowed" and the whole response is DROPPED — the page renders
// empty, the console stays clean and every request answered 200. The
// spelling is upstream's own convention for a plugin type
// (`leaderboard-entries`), and each constant here has a matching entry in
// `frontend/packages/plugins/ledger/js/models.js`.
const (
	// TypeLedgerBalance is a member's balance summary.
	TypeLedgerBalance = "ledger-balance"
	// TypeLedgerEntry is one row of a member's history.
	TypeLedgerEntry = "ledger-entries"
	// TypeLedgerFreeze is one two-phase hold.
	TypeLedgerFreeze = "ledger-freezes"
	// TypeLedgerLevel is a member's standing on the ladder.
	TypeLedgerLevel = "ledger-level"
	// TypeLedgerEntitlement is one granted privilege.
	TypeLedgerEntitlement = "ledger-entitlements"
	// TypeLedgerPrivilege is one entry in the shop.
	TypeLedgerPrivilege = "ledger-privileges"
	// TypeLedgerRedemption is a completed redemption.
	TypeLedgerRedemption = "ledger-redemptions"
	// TypeLedgerAdjustment is an administrator's manual adjustment.
	TypeLedgerAdjustment = "ledger-adjustments"
	// TypeLedgerBatchAdjustment is a batch adjustment's outcome.
	TypeLedgerBatchAdjustment = "ledger-batch-adjustments"
	// TypeLedgerReversal is a correction entry.
	TypeLedgerReversal = "ledger-reversals"
	// TypeLedgerAward is a featured or pinned award.
	TypeLedgerAward = "ledger-awards"
	// TypeLedgerReconciliation is a reconciliation run's outcome.
	TypeLedgerReconciliation = "ledger-reconciliations"
	// TypeLedgerRule is one settlement rule.
	TypeLedgerRule = "ledger-rules"
	// TypeLedgerLevelDefinition is one rung of the ladder, for the admin.
	TypeLedgerLevelDefinition = "ledger-levels"
	// TypeLedgerAuditLog is one audit row.
	TypeLedgerAuditLog = "ledger-audit-logs"
	// TypeLedgerSummary is the instance-wide ledger summary.
	TypeLedgerSummary = "ledger-summary"
)
