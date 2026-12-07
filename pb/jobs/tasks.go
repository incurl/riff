package jobs

import (
	"strings"
	"time"

	"github.com/mikestefanello/backlite"
)

// Queue names.
//
// A queue's name is also the value stored in `backlite_tasks.queue`, so it is
// part of the on-disk contract: renaming one orphans the rows of the old name
// (they would be picked up and handed to a queue that no longer exists). Treat
// them as stable identifiers.
const (
	// QueueEmail delivers notification emails over SMTP.
	QueueEmail = "email"
	// QueueWebhook delivers user webhooks to their receivers.
	QueueWebhook = "webhook"
	// QueueMemoLinks fetches link-preview metadata for a memo's links.
	QueueMemoLinks = "memo_links"
	// QueueMotionMedia inspects an uploaded attachment for an embedded video.
	QueueMotionMedia = "motion_media"
	// QueueMinifluxRefresh polls one Miniflux feed.
	//
	// One task per FEED, not per user: a feed is one reader's subscription, so
	// two readers subscribed to the same URL are two rows and two polls. That
	// is upstream's model, and sharing the poll would make one reader's
	// conditional-GET headers decide what the other sees.
	QueueMinifluxRefresh = "miniflux_refresh"
	// QueueInkOSChapter writes one chapter of one book.
	//
	// One task per CHAPTER, not per book: chapters are strictly sequential (a
	// chapter's patch is refused if it is not exactly one past the last applied
	// one), so two tasks for one book are two tasks where the second can only
	// fail. Concurrency belongs ACROSS books.
	QueueInkOSChapter = "inkos_chapter"
	// QueueInkOSTranslation translates one book.
	//
	// One task per BOOK, not per chapter: the translation RUN is resumable, so a
	// task that dies half way leaves its progress on disk and the next task
	// continues from there. A task per chapter would be a task per resume, and
	// the queue would have to know which chapter a failure left off at.
	QueueInkOSTranslation = "inkos_translation"
	// QueueInkOSReconstruction reconstructs one book's state.
	//
	// One task per BOOK: the reconstruction is a model call per chapter, and a
	// task that dies half way leaves the chapters it finished applied — so the
	// next task continues from there rather than starting over.
	QueueInkOSReconstruction = "inkos_reconstruction"
)

// Retention keeps every finished task for a week, with its payload only when
// the task FAILED. The payload of a successful task is noise after the fact,
// while the payload of a failed one is the only way to see what the worker was
// asked to do. The dashboard reads this table, so a week is the operator's
// window into what the instance has been doing.
var retainedForAWeek = &backlite.Retention{
	Duration: 7 * 24 * time.Hour,
	Data:     &backlite.RetainData{OnlyFailed: true},
}

// EmailTask delivers one inbox notification's email.
//
// The payload is the notification's ID, not its content: the row is the source
// of truth, and by the time the worker runs the receiver may have deleted it
// (a no-op, not an error). Storing an id also keeps the queue table small and
// the payload free of the account's email address.
type EmailTask struct {
	NotificationID string `json:"notification_id"`
	// Collection is the table the notification lives in.
	//
	// There are TWO, and they are not the same table: the memos inbox writes
	// `notifications`, and the forum writes `forum_notifications` (its own
	// collection, with its own kind values and relationship fields). The
	// payload therefore has to name the one it means — a task that only carried
	// an id would make the worker choose, and choosing wrong is a silent
	// no-op.
	//
	// Empty means `notifications`: a task queued by a binary that did not have
	// this field yet is still deliverable.
	Collection string `json:"collection,omitempty"`
}

// NotificationCollection is the task's collection, defaulted.
func (t EmailTask) NotificationCollection() string {
	if strings.TrimSpace(t.Collection) == "" {
		return "notifications"
	}
	return t.Collection
}

// Config implements backlite.Task.
//
// Five attempts with a one-minute backoff spans five minutes, which covers a
// provider's transient 4xx/5xx burst without keeping a stale email queued for
// hours. A permanent failure (a wrong password) is reported once, then dropped.
func (EmailTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueEmail,
		MaxAttempts: 5,
		Timeout:     60 * time.Second,
		Backoff:     time.Minute,
		Retention:   retainedForAWeek,
	}
}

// WebhookTask delivers one `webhook_deliveries` row.
//
// MaxAttempts is 1 on purpose: the row owns its own retry schedule (an
// exponential backoff persisted in `next_attempt_at`, capped at 30 minutes),
// and the worker RE-ENQUEUES itself for the next attempt. Letting Backlite
// retry as well would give the receiver two independent retry schedules and
// make `attempts` — the number the operator reads — meaningless.
type WebhookTask struct {
	DeliveryID string `json:"delivery_id"`
}

// Config implements backlite.Task.
func (WebhookTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueWebhook,
		MaxAttempts: 1,
		Timeout:     30 * time.Second,
		Retention:   retainedForAWeek,
	}
}

// MemoLinksTask fetches the link previews of one memo's links.
type MemoLinksTask struct {
	MemoID string `json:"memo_id"`
}

// Config implements backlite.Task.
//
// Three attempts with a 30-second backoff: the work is one HTTP GET per link,
// and a site that is briefly unreachable is worth retrying. A site that is
// permanently gone leaves the link row without metadata, which the feed
// renders as a plain link — the same thing an unfurler that gave up shows.
func (MemoLinksTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueMemoLinks,
		MaxAttempts: 3,
		Timeout:     30 * time.Second,
		Backoff:     30 * time.Second,
		Retention:   retainedForAWeek,
	}
}

// MotionMediaTask inspects one uploaded attachment.
type MotionMediaTask struct {
	// Collection is the physical collection the attachment lives in
	// (`patches` or `samples`).
	Collection string `json:"collection"`
	// RecordID is the attachment row's id.
	RecordID string `json:"record_id"`
}

// Config implements backlite.Task.
//
// The work is a local disk read, so it needs no long backoff; three attempts
// at 15 seconds absorb a transient read error (a file being written while the
// hook fires) without retrying a corrupt file for minutes.
func (MotionMediaTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueMotionMedia,
		MaxAttempts: 3,
		Timeout:     time.Minute,
		Backoff:     15 * time.Second,
		Retention:   retainedForAWeek,
	}
}

// MinifluxRefreshTask polls one feed.
type MinifluxRefreshTask struct {
	// FeedID is the `miniflux_feeds` row to poll.
	FeedID string `json:"feed_id"`
	// UserID is the feed's owner. Carried so the worker can scope its read
	// without a second lookup, and so a task whose feed was deleted is a
	// clean no-op rather than an unscoped read.
	UserID string `json:"user_id"`
	// Force skips the conditional GET and re-processes existing entries,
	// which is what the reader's "refresh this feed now" action means.
	Force bool `json:"force,omitempty"`
}

// Config implements backlite.Task.
//
// MaxAttempts is 1 on purpose: THE FEED ROW OWNS ITS OWN RETRY SCHEDULE. A
// refresh that fails advances `next_check_at` (by the scheduler's interval, or
// by the server's own Retry-After) and increments `parsing_error_count`, and
// those two columns are what the operator reads and what the scheduler acts on.
// Letting Backlite retry as well would give the feed two independent schedules
// and make both columns lie — the same reasoning as WebhookTask.
//
// The timeout is generous because one refresh may fetch the feed AND, for a
// crawler feed, every new entry's page. A feed with 20 new items at 2 s each is
// 40 s before the feed itself is counted.
func (MinifluxRefreshTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueMinifluxRefresh,
		MaxAttempts: 1,
		Timeout:     2 * time.Minute,
		Retention:   retainedForAWeek,
	}
}

// InkOSChapterTask writes one chapter through the InkOS pipeline.
//
// # Why MaxAttempts is 1, when the work is mostly LLM calls
//
// Because the pipeline is NOT idempotent: it settles a patch into authoritative
// state. A retry after a failure that happened AFTER the patch was applied would
// find the chapter already applied and be refused as a gap — so Backlite retrying
// on its own would produce a row that fails for a misleading reason.
//
// The recovery path is explicit instead: every run takes a rollback snapshot BEFORE
// generating, so an operator (or the caller) inspects the failure in the dashboard,
// rolls back if the state moved, and enqueues again. That is the same rule the
// webhook queue follows — the row owns its retry schedule, not the queue.
type InkOSChapterTask struct {
	// BookID names the book folder.
	BookID string `json:"book_id"`
	// Chapter is the chapter to write.
	Chapter int `json:"chapter"`
	// Brief is the author's direction for this chapter.
	Brief string `json:"brief,omitempty"`
	// TargetWords bounds the draft.
	TargetWords int `json:"target_words,omitempty"`
	// StyleID names a style reference under the book's `styles/` folder whose
	// analysis should guide the drafting.
	//
	// It travels as an ID rather than as the rendered guide, because the guide is
	// derived from a file that can be re-analysed: a task queue carries the
	// author's CHOICE, and the worker reads the current analysis. A task that
	// carried the guide itself would draft from a stale one after a re-analysis.
	//
	// An empty StyleID is a book written without a reference, which is the
	// ordinary case.
	StyleID string `json:"style_id,omitempty"`
}

// Config implements backlite.Task.
//
// The timeout is long on purpose: a chapter is seven model calls, and the drafting
// one can run for minutes on a large book. A timeout shorter than the work would
// kill a run that is progressing normally and leave its snapshot as the only
// evidence.
func (InkOSChapterTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueInkOSChapter,
		MaxAttempts: 1,
		Timeout:     30 * time.Minute,
		Retention:   retainedForAWeek,
	}
}

// InkOSTranslationTask translates one book.
//
// # Why MaxAttempts is 1, when the work is mostly model calls
//
// Because the translation is RESUMABLE: the run writes each finished segment to
// disk before the next batch, so a retry continues from where the failed one
// stopped rather than starting over.
//
// A retry on its own would still be wrong for a different reason: the run is
// long, and a provider that is down for an hour would spend the queue's whole
// budget on the same book. The row owns its retry schedule, not the queue — the
// same rule the chapter queue and the webhook queue follow.
type InkOSTranslationTask struct {
	// BookID names the book folder, and the translation project with it.
	BookID string `json:"book_id"`
}

// Config implements backlite.Task.
//
// The timeout is long on purpose: a book is a model call per batch, and a long
// book is many batches. A timeout shorter than the work would kill a run that is
// progressing normally.
func (InkOSTranslationTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueInkOSTranslation,
		MaxAttempts: 1,
		Timeout:     60 * time.Minute,
		Retention:   retainedForAWeek,
	}
}

// InkOSReconstructionTask reconstructs one book's state.
//
// # Why MaxAttempts is 1
//
// Because the reconstruction goes through the SAME reducer the pipeline uses,
// and the reducer refuses a delta for a chapter that is not exactly one past
// the last applied one. So a retry after a failure that happened AFTER a
// chapter was applied would find the next chapter refused as a gap — the same
// reason the chapter queue does not retry.
//
// The recovery path is explicit instead: the operator inspects the failure in
// the dashboard and enqueues again.
type InkOSReconstructionTask struct {
	// BookID names the book folder.
	BookID string `json:"book_id"`
}

// Config implements backlite.Task.
//
// The timeout is long on purpose: a reconstruction is a model call per chapter,
// and a long book is many chapters.
func (InkOSReconstructionTask) Config() backlite.QueueConfig {
	return backlite.QueueConfig{
		Name:        QueueInkOSReconstruction,
		MaxAttempts: 1,
		Timeout:     60 * time.Minute,
		Retention:   retainedForAWeek,
	}
}
