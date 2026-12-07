# Points Ledger

A double-entry, append-only points ledger for the forum.

> **This is a reputation and privilege system, not a financial asset.**
> There is no member-to-member transfer, no recharge, no withdrawal, no
> cash exchange and no external trading or pricing. Points exist only inside
> the forum, and only to recognise contribution and unlock forum privileges.

## The five properties

| Property | How it is enforced |
| --- | --- |
| The ledger is the truth | An account's balance is `SUM(credits) − SUM(debits)` over `ledger_transactions`. `ledger_accounts.balance` is a **cache** for rendering; no authorisation question reads it. |
| Every settlement is idempotent | A unique index on `idempotency_key`. A retry, a double-dispatched event or two concurrent requests settle once and return the original transaction. |
| The ledger is immutable | `BEFORE UPDATE` / `BEFORE DELETE` **database triggers** on `ledger_transactions` `RAISE(ABORT, …)`. Not a Go convention — a migration, a script or PocketBase's own record API cannot bypass it. Corrections are **reversal** entries. |
| Consumption is two-phase | A redemption FREEZES value into a per-member escrow account, then COMMITS or UNFREEZES. The freeze is a real double-entry movement, so held value is neither created nor destroyed. |
| Small footprint | No cache, no goroutine, no queue. The engine is a value over collection names; the only background work is three cron tasks the module installs on PocketBase's own scheduler. |

## Collections

All carry the forum's prefix (`forum_` by default) and have **nil CRUD
rules** — every read and write goes through this plugin's routes, so the
generic record API cannot mint points or read another member's balance.

| Collection | Holds |
| --- | --- |
| `ledger_accounts` | The nodes: member point accounts, per-member escrow, and the forum's own reward-pool / compensation / liability / penalty accounts. |
| `ledger_transactions` | The immutable ledger. `from_account` + `to_account` of equal amount, so the platform total is constant. |
| `ledger_frozen_records` | Two-phase holds: serial, amount, order, expiry, phase. Mutable by design — its final state *is* the audit trail. |
| `ledger_point_rules` | Per-action amounts, daily count/amount limits, cooldown, group exclusions. |
| `ledger_user_levels` | The level ladder: thresholds and privileges. |
| `ledger_audit_logs` | Every administrator action, with a **required** reason. |
| `ledger_entitlements` | The granted privileges a member may use, with their own expiry. |

## REST API

Mounted beneath the forum base path, so every URL is `<basePath>/api/ledger/…`.
Responses are JSON:API. Every write route needs an `idempotencyKey`.

### A member's own surface

| Method | Path | Answers |
| --- | --- | --- |
| `GET` | `/balance` | `balance`, `frozen`, `available`, `totalIn`, `totalOut` — read from the ledger. |
| `GET` | `/history` | The member's ledger, newest first. `filter[action]`, `page[limit]`, `page[offset]`. |
| `GET` | `/freezes` | The member's holds. `filter[status]`. |
| `GET` | `/level` | Level, points, progress to the next level. |
| `GET` | `/entitlements` | The privileges in force right now. |
| `GET` | `/privileges` | The shop: each privilege's cost and duration. |
| `POST` | `/redeem` | `{privilege, value, idempotencyKey}` — freeze → fulfil → commit, atomically. |

### The administrator's surface (403 for a non-administrator)

| Method | Path | Does |
| --- | --- | --- |
| `POST` | `/admin/adjust` | `{userId, amount, deduct, remark, idempotencyKey}` — a reason is **required**. |
| `POST` | `/admin/batch` | `{userIds, amount, deduct, remark, idempotencyKey}` — reports what it could not do. |
| `POST` | `/admin/freeze` | `{userId, amount, remark, idempotencyKey, minutes}` — a mandatory hold. |
| `POST` | `/admin/unfreeze` | `{freezeSn, remark}` — releases a hold. |
| `POST` | `/admin/transactions/{id}/reverse` | `{remark}` — the **only** correction the ledger permits. |
| `POST` | `/admin/award` | `{postId, action}` — a featured/pinned award. |
| `POST` | `/admin/reconcile` | `{dryRun}` — the one-click reconciliation. |
| `GET`/`POST`/`PATCH`/`DELETE` | `/admin/rules[/{action}]` | The settlement rules. |
| `GET`/`POST`/`PATCH`/`DELETE` | `/admin/levels[/{level}]` | The level ladder. |
| `GET` | `/admin/audit` | The audit trail. `filter[action]`, `filter[target]`. |
| `GET` | `/admin/summary` | `totalSupply`, `accounts`, `transactions`, `frozenTotal`. |

A `PATCH`/`DELETE` is reachable as a `POST` carrying
`X-HTTP-Method-Override`, because the reused Flarum frontend rewrites every
method other than GET and POST — and PocketBase matches the real method
before any handler runs. A plain POST to a twin is refused with a 405.

## Default rule template

Seeded on first run; an operator's saved rule is never overwritten.

| Action | Points | Daily count | Cooldown | Daily amount | On by default |
| --- | --- | --- | --- | --- | --- |
| `register` | 100 | 1 | — | 100 | yes |
| `daily_sign_in` | 5 | 1 | — | 5 | no |
| `create_discussion` | 10 | 5 | 300 s | 50 | yes |
| `create_post` | 2 | 20 | 60 s | 40 | yes |
| `post_liked` | 2 | 50 | — | 100 | no |
| `post_featured` | 20 | 5 | — | 100 | no |
| `post_pinned` | 15 | 5 | — | 75 | no |
| `post_deleted` | −5 | — | — | — | no |
| `violation` | −20 | — | — | — | no |
| `report_valid` | 5 | 10 | — | 50 | no |
| `report_invalid` | −2 | 10 | — | 20 | no |

Only the three participation rewards are on by default: a plugin that
silently began awarding points on a forum that never asked for them would
be a surprise with a financial consequence.

A **zero** `daily_limit`, `cooldown_seconds` or `daily_amount_limit` means
UNLIMITED — not "nothing". When a member is near the daily amount limit the
settlement is **partial** (they are paid what is left), not refused.

## Levels

`Newcomer` 0 · `Member` 100 · `Regular` 500 · `Veteran` 2000 · `Legend` 10000.

A level is **derived** from accumulated (earned) points, never stored, so a
threshold change re-levels everybody at once and spending never demotes.

## Scheduled work

| Job | Schedule | Does |
| --- | --- | --- |
| `riff-ledger:reconcile-balances` | hourly | Recomputes every cached balance from the ledger, corrects drift and **audits** each correction. |
| `riff-ledger:platform-total` | daily | Measures the total supply against the last baseline; a change means a row was written outside the engine. |
| `riff-ledger:release-expired` | every 15 min | Returns the value of every lapsed hold, so a stuck redemption cannot strand points. |

## Two traps this package documents, because both were hit

**dbx does not substitute a `{:name}` placeholder in a `Select` fragment
when the query also carries a `Where`.** A `CASE WHEN to_account =
{:account}` combined with a `Where` reaches SQLite with the placeholder
unbound, every branch is false, and the aggregate silently returns zero —
which reads as "this account holds nothing", not as an error. Measured: the
same statement answers 100 with no `Where` and 0 with one. Every balance
sum here is therefore two indexed queries, one per leg.

**A required number of `0` is refused as blank.** `threshold` and a rule's
`amount` are deliberately NOT `Required`: zero is the entry level's
threshold and the way an operator switches a rule off, and marking them
required made the seed fail on every fresh install.
