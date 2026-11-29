// Package jobs is riff's durable background-work engine.
//
// Every asynchronous workload the instance performs — notification email,
// user-webhook delivery, link previews and motion-photo inspection — runs on
// one embedded Backlite queue that stores its tasks in PocketBase's OWN SQLite
// database. There is no Redis, no external worker and no cron: the dispatcher
// and its worker pool are goroutines inside the same process as the HTTP
// server, started on `OnServe` and stopped on `OnBootstrapClear`/`OnTerminate`.
//
// # Why a package of its own
//
// The work itself belongs to the packages that own the data (email bodies to
// `pb/hooks`' dispatcher, webhook rows to the outbox), while the durable
// execution engine belongs to nobody in particular. This package is the
// engine: it declares the task types, owns the Backlite client and its
// lifecycle, and calls back into the work through the narrow interfaces in
// [Workers]. The dependency arrow therefore points one way — `pb/hooks`
// imports `pb/jobs`, never the reverse — which is what keeps the queue free of
// memo/space vocabulary (`internal/` layering would otherwise reject it).
//
// # The one thing that is NOT transactional
//
// The design goal is that a task is enqueued in the same database transaction
// as the row it describes. PocketBase does not expose the underlying
// `*sql.Tx` of its transaction-scoped app (`dbx.Tx` keeps it private), so a
// task cannot join the caller's transaction. Every enqueue therefore happens
// in its own transaction, and every worker is written to tolerate a task whose
// subject row is missing: a write that rolls back after the hook ran leaves an
// orphan task that runs once, finds nothing, and succeeds. That is a benign
// empty execution, not a duplicate delivery — the alternative (dropping the
// task) would lose real work. See DECISIONS.md for the full rationale.
//
// # No polling
//
// Backlite's dispatcher sleeps on a channel, not a database poll: adding a
// task calls `Notify()` after the insert commits, which wakes the dispatcher
// immediately. The library's own one-second ticker exists only to schedule
// tasks whose `process_at` is in the future, and the tick is skipped while the
// queue is empty.
//
// # The operator surface
//
// `inspect.go` is the read side the forum's admin panel needs — the counts, the
// failed list, retry/delete — plus the pause. Both come from the engine rather
// than from a second set of counters, so what an operator sees cannot drift from
// what the dispatcher is doing: the numbers are COUNT queries over Backlite's own
// tables, and a retry decodes the retained payload back into its task type.
//
// A pause is honoured per QUEUE, in the processors this package registers: a task
// whose queue is paused re-enqueues itself with a wait and spends no attempt. The
// set lives in memory here and is replayed from a stored setting at boot by the
// caller that owns that setting (the forum module), which is why this package
// still imports no riff package but `internal/` — it knows the queues, not where
// an operator's choice is kept.
package jobs
