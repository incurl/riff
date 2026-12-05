package miniflux

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The operator's status report.

// TestStatus_TheReportCountsTheFeeds pins the feed numbers.
func TestStatus_TheReportCountsTheFeeds(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	healthy := newTestFeed(t, store, user.Id, "https://healthy.example.org/feed.xml")
	healthy.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(healthy))

	broken := newTestFeed(t, store, user.Id, "https://broken.example.org/feed.xml")
	broken.ParsingErrorCount = 3
	broken.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(broken))

	module := newTestModule(t, app)
	report, err := module.buildStatusReport()
	require.NoError(t, err)

	assert.Equal(t, 2, report.Feeds.Total)
	assert.Equal(t, 1, report.Feeds.WithErrors, "one feed has failed at least once")
	assert.Equal(t, 0, report.Feeds.DueNow, "neither is due")
	assert.True(t, report.Enabled)
	assert.Equal(t, "test", report.Version)
}

// TestStatus_DueNowIsNotCappedByTheBatchSize pins the count the report uses.
//
// The scheduler's own selection is BATCHED, so measuring a backlog with
// len(DueFeeds(...)) caps at the batch size — an operator with 300 overdue feeds
// and a batch of 100 would read "100". The report must say 300.
func TestStatus_DueNowIsNotCappedByTheBatchSize(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	// Three due feeds, and a batch size of ONE.
	for _, url := range []string{
		"https://a.example.org/feed.xml",
		"https://b.example.org/feed.xml",
		"https://c.example.org/feed.xml",
	} {
		feed := newTestFeed(t, store, user.Id, url)
		feed.NextCheckAt = time.Now().Add(-time.Hour)
		require.NoError(t, store.UpdateFeed(feed))
	}

	module := newTestModule(t, app)
	module.settings.BatchSize = 1

	report, err := module.buildStatusReport()
	require.NoError(t, err)

	assert.Equal(t, 3, report.Feeds.DueNow,
		"the due count must not be capped by the batch size")
}

// TestStatus_TheOldestPollIsReported pins the number that reveals a stopped
// poller: an instance where nothing has been polled looks healthy until this
// value stops advancing.
func TestStatus_TheOldestPollIsReported(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	recent := newTestFeed(t, store, user.Id, "https://recent.example.org/feed.xml")
	recent.CheckedAt = time.Now().Add(-time.Hour)
	recent.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(recent))

	oldest := newTestFeed(t, store, user.Id, "https://oldest.example.org/feed.xml")
	oldest.CheckedAt = time.Now().Add(-48 * time.Hour)
	oldest.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(oldest))

	module := newTestModule(t, app)
	report, err := module.buildStatusReport()
	require.NoError(t, err)

	require.NotEmpty(t, report.Feeds.OldestCheckedAt)
	parsed, err := time.Parse(time.RFC3339, report.Feeds.OldestCheckedAt)
	require.NoError(t, err)
	assert.WithinDuration(t, oldest.CheckedAt, parsed, time.Minute)
}

// TestStatus_NoPollLeavesTheTimestampEmpty pins that "never polled" is an EMPTY
// field rather than a zero date, which would read as 1970 in a dashboard.
func TestStatus_NoPollLeavesTheTimestampEmpty(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")

	feed := newTestFeed(t, store, user.Id, "https://never.example.org/feed.xml")
	feed.NextCheckAt = time.Now().Add(time.Hour)
	require.NoError(t, store.UpdateFeed(feed))

	module := newTestModule(t, app)
	report, err := module.buildStatusReport()
	require.NoError(t, err)

	assert.Empty(t, report.Feeds.OldestCheckedAt)
}

// TestStatus_NoQueueIsReportedAsAbsent pins that an app without a queue shows a
// NULL queue rather than an empty one.
//
// "The dispatcher is running and idle" and "there is no dispatcher" are
// different facts, and an operator debugging a stalled poller needs the right one.
func TestStatus_NoQueueIsReportedAsAbsent(t *testing.T) {
	app := newTestApp(t)

	module := newTestModule(t, app)
	report, err := module.buildStatusReport()
	require.NoError(t, err)

	assert.Nil(t, report.Queue, "an app with no queue must report no queue")
}

// TestStatus_TheQueueIsReportedWhenInstalled pins the other half.
func TestStatus_TheQueueIsReportedWhenInstalled(t *testing.T) {
	app := newTestApp(t)
	bootQueue(t, app)

	module := newTestModule(t, app)
	report, err := module.buildStatusReport()
	require.NoError(t, err)

	require.NotNil(t, report.Queue)
	// The queue publishes a row per known queue even when empty, because the
	// dashboard renders a pause switch per name.
	assert.Contains(t, report.Queue.Queues, "miniflux_refresh")
}

// TestStatus_TheSchedulerSettingsArePublished pins that the report says WHY a
// feed might not be polled: an error limit above zero is the answer to "my feed
// stopped updating".
func TestStatus_TheSchedulerSettingsArePublished(t *testing.T) {
	app := newTestApp(t)

	module := newTestModule(t, app)
	module.settings.Scheduler = "entry_frequency"
	module.settings.BatchSize = 42
	module.settings.ErrorLimit = 9

	report, err := module.buildStatusReport()
	require.NoError(t, err)

	assert.Equal(t, "entry_frequency", report.Scheduler.Scheduler)
	assert.Equal(t, 42, report.Scheduler.BatchSize)
	assert.Equal(t, 9, report.Scheduler.ErrorLimit)
}
