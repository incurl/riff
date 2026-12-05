package miniflux

import (
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/jobs"
)

// The operator's view of the poller.
//
// Requirement: "Add simple status endpoints under /flux/status to inspect feed
// fetching health, last fetch timestamps, and pending Backlite jobs."
//
// The three questions an operator actually has, in the order they ask them:
//
//  1. Is the poller running, and is anything stuck?   -> the queue's counts
//  2. Are the feeds healthy?                          -> how many are broken
//  3. When did anything last happen?                  -> the oldest and newest poll
//
// The queue numbers come from pb/jobs, which reads Backlite's OWN rows rather
// than keeping a second set of counters — a counter that drifted from the
// dispatcher would be a status page that lies. The feed numbers are one indexed
// count and two MIN/MAX reads.
//
// It is administrator-only. The counts are not secret, but the payload names the
// instance's scale and its broken feeds, and a reader has no use for either.

// StatusReport is the shape `GET /flux/status` answers with.
//
// The JSON names are snake_case to match the module's other wire shapes (the
// REST API's), not the forum's JSON:API — this endpoint serves an operator with
// `curl`, not a browser application.
type StatusReport struct {
	// Enabled is the operator's poller switch.
	Enabled bool `json:"enabled"`
	// Version is the mounted version string.
	Version string `json:"version"`

	// Feeds counts the subscriptions.
	Feeds StatusFeeds `json:"feeds"`

	// Queue is the background engine's depth. A nil Queue means the app runs no
	// queue at all, which is a different fact from an empty one.
	Queue *jobs.Stats `json:"queue,omitempty"`

	// Scheduler reports the scan's settings, so an operator can see WHY a feed
	// is not being polled (a long interval, or an error limit that excluded it).
	Scheduler StatusScheduler `json:"scheduler"`
}

// StatusFeeds is the feed health summary.
type StatusFeeds struct {
	// Total is every subscription on the instance.
	Total int `json:"total"`
	// WithErrors is how many have failed at least once. A non-zero value is not
	// a failure of the instance: a feed that is temporarily offline is the
	// ordinary case.
	WithErrors int `json:"with_errors"`
	// DueNow is how many are due to be polled, which is what the next tick will
	// enqueue. A number that stays high across ticks is a backlog.
	DueNow int `json:"due_now"`

	// OldestCheckedAt is the least recent successful poll, RFC 3339. An empty
	// value means nothing has ever been polled.
	//
	// It is the single most useful number here: a poller that has stopped looks
	// exactly like one that is working, until this value stops advancing.
	OldestCheckedAt string `json:"oldest_checked_at,omitempty"`
}

// StatusScheduler is the scan's configuration, as the module resolved it.
type StatusScheduler struct {
	Scheduler string `json:"scheduler"`
	// BatchSize is how many feeds one tick enqueues.
	BatchSize int `json:"batch_size"`
	// ErrorLimit is the failure count above which a feed is skipped. Zero means
	// no feed is ever skipped.
	ErrorLimit int `json:"error_limit"`
}

// statusHandler answers the status report.
func (m *Module) statusHandler(e *core.RequestEvent) error {
	// e.Auth is NIL for an anonymous caller — dereferencing it panics, and
	// PocketBase's recovery turns that into a 500 rather than the 403 the gate
	// means. The nil check is the gate, not a formality.
	if e.Auth == nil || !e.Auth.IsSuperuser() {
		// 403, not 404: the endpoint's existence is not the secret, the numbers
		// are. Hiding it would only make an operator think it was not mounted.
		return e.ForbiddenError("administrator access is required", nil)
	}

	report, err := m.buildStatusReport()
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}
	return e.JSON(http.StatusOK, report)
}

// buildStatusReport assembles the report.
//
// It is split from the handler so a test can assert the numbers without a
// request, and so the handler stays the two things it should be: the gate and
// the encoding.
func (m *Module) buildStatusReport() (StatusReport, error) {
	report := StatusReport{
		Enabled: m.settings.FetchEnabled,
		Version: m.opts.Version,
		Scheduler: StatusScheduler{
			Scheduler:  m.settings.Scheduler,
			BatchSize:  m.settings.BatchSize,
			ErrorLimit: m.settings.ErrorLimit,
		},
	}

	total, withErrors, err := m.store.CountAllFeeds()
	if err != nil {
		return report, err
	}
	report.Feeds.Total = total
	report.Feeds.WithErrors = withErrors

	// DueNow uses the scheduler's own PREDICATE, so the number matches what the
	// next tick will select. It is a COUNT rather than len(DueFeeds(...)) because
	// that call is batched: measuring a backlog with it caps at the batch size,
	// so an operator with 5,000 overdue feeds would read "200".
	dueNow, err := m.store.CountDueFeeds(nowFunc(), m.settings.ErrorLimit)
	if err != nil {
		return report, err
	}
	report.Feeds.DueNow = dueNow

	oldest, err := m.store.OldestCheckedAt()
	if err != nil {
		return report, err
	}
	if !oldest.IsZero() {
		report.Feeds.OldestCheckedAt = oldest.UTC().Format(time.RFC3339)
	}

	// A nil service means the app runs no queue (a bare test app). Reporting an
	// empty Stats instead would claim the dispatcher is running and idle, which
	// is a different and wrong statement.
	if service := jobs.FromApp(m.app); service != nil {
		stats, err := service.Stats()
		if err != nil {
			return report, err
		}
		report.Queue = &stats
	}

	return report, nil
}
