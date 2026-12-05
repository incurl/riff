package jobs

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/mikestefanello/backlite"
	"github.com/pkg/errors"
)

// The queue's operator surface, in upstream Flarum's vocabulary.
//
// Upstream's admin application reads three things from its payload — the queue
// DRIVER, the KNOWN queue names and the PAUSED ones — and two endpoints behind
// them (`/api/queue/stats` and `/api/queue/failed`) plus a pause control that
// posts to `/api/queue/pause`. This file is the engine's half of that contract:
// the counts, the failed list, the retry/delete verbs and the pause state.
//
// The names in the JSON tags are upstream's, because the shapes travel to a
// vendored component (`QueueWidget.tsx`, `FailedJobsModal.tsx`) this port does
// not fork.
const (
	// PausedAll is upstream's spelling for "every queue".
	PausedAll = "*"

	// pausedRequeueDelay is how long a task waits before it tries again when
	// its queue is paused.
	//
	// Pausing cannot HOLD a task in this engine — Backlite v0.8.0 has no
	// per-queue hold — so a paused task re-enqueues itself with this wait, and
	// the attempt it used is not counted against it (the run succeeded). A
	// minute keeps a resume responsive without churning the queue table, which
	// matters because every pending task of the paused queue moves once per
	// delay.
	pausedRequeueDelay = time.Minute

	// failedJobsLimit caps the failed list the admin page renders.
	failedJobsLimit = 100

	// ConnectionName is what the failed-jobs view reports as the connection.
	//
	// Upstream's rows name a Laravel queue connection; this port has exactly
	// one, and naming it keeps the record honest rather than leaving a null
	// the UI would have to explain.
	ConnectionName = "backlite"
)

// QueueNames returns the queue names, in a stable order.
//
// Upstream publishes `knownQueues` so the admin application can offer a pause
// switch per queue; the order here is the order the panel renders them in, so it
// is fixed rather than taken from a map.
func QueueNames() []string {
	return []string{QueueEmail, QueueWebhook, QueueMemoLinks, QueueMotionMedia, QueueMinifluxRefresh}
}

// QueueTotals is the widget's summary line.
type QueueTotals struct {
	Pending  int `json:"pending"`
	Reserved int `json:"reserved"`
	Failed   int `json:"failed"`
}

// QueueCounts is one queue's pending/reserved pair.
type QueueCounts struct {
	Pending  int `json:"pending"`
	Reserved int `json:"reserved"`
}

// Stats is the shape `GET /api/queue/stats` answers with.
type Stats struct {
	Totals QueueTotals            `json:"totals"`
	Queues map[string]QueueCounts `json:"queues"`
}

// FailedJob is one row of `GET /api/queue/failed`.
//
// `name` is the queue name in this port: Backlite keys a task by its queue, and
// the payload carries no class name, so the queue IS the task's identity (the
// four queues are the four task kinds).
type FailedJob struct {
	ID         string `json:"id"`
	Connection string `json:"connection"`
	Queue      string `json:"queue"`
	Name       string `json:"name"`
	FailedAt   string `json:"failed_at"`
	Exception  string `json:"exception"`
}

// Stats returns the queue's live counts.
//
// The three numbers are the widget's tiles, and they are read from Backlite's own
// tables rather than counted in memory: the dispatcher owns those rows, so a
// second counter would drift the first time a worker died mid-task.
//
// With no database handle (a bare test app) the answer is zeros for the four
// known queues, which is the truth: nothing is queued, because nothing is
// running.
func (s *Service) Stats() (Stats, error) {
	stats := EmptyStats()

	db := s.sqlDB()
	if db == nil {
		return stats, nil
	}

	reservedSinceSec := time.Now().Add(-releaseAfter).Unix()

	// Pending: every queued row, including the ones waiting on `wait_until` —
	// upstream counts "pending" as "not yet executed", which is what an
	// operator means by a backlog. Reserved: the rows a worker has claimed and
	// not yet finished, which is "running" on the dashboard.
	rows, err := db.Query(`SELECT queue, COUNT(*), SUM(CASE WHEN claimed_at IS NOT NULL AND claimed_at >= ? THEN 1 ELSE 0 END)
		FROM backlite_tasks GROUP BY queue`, reservedSinceSec)
	if err != nil {
		return stats, errors.Wrap(err, "jobs: could not read the queue totals")
	}
	defer rows.Close()

	for rows.Next() {
		var (
			queue    string
			pending  int
			reserved sql.NullInt64
		)
		if err := rows.Scan(&queue, &pending, &reserved); err != nil {
			return stats, errors.Wrap(err, "jobs: could not read the queue totals")
		}

		counts := stats.Queues[queue]
		counts.Pending = pending
		counts.Reserved = int(reserved.Int64)
		stats.Queues[queue] = counts

		stats.Totals.Pending += pending
		stats.Totals.Reserved += int(reserved.Int64)
	}
	if err := rows.Err(); err != nil {
		return stats, errors.Wrap(err, "jobs: could not read the queue totals")
	}

	// Failed: the retained rows Backlite gave up on. Every task here declares a
	// retention window, so the list is bounded by it.
	if err := db.QueryRow(`SELECT COUNT(*) FROM backlite_tasks_completed WHERE succeeded = 0`).Scan(&stats.Totals.Failed); err != nil {
		return stats, errors.Wrap(err, "jobs: could not count the failed tasks")
	}

	return stats, nil
}

// EmptyStats is the answer with nothing queued, naming every known queue.
//
// The names are published even at zero, because the panel renders a pause switch
// per name: an empty map would render a panel with no controls at all.
func EmptyStats() Stats {
	stats := Stats{Queues: make(map[string]QueueCounts, len(QueueNames()))}
	for _, name := range QueueNames() {
		stats.Queues[name] = QueueCounts{}
	}
	return stats
}

// FailedJobs returns the failed tasks, newest first.
//
// The exception is Backlite's own error text, which is what an operator needs to
// decide whether a retry is worth it — the same reason upstream stores the
// exception with the row.
func (s *Service) FailedJobs() ([]FailedJob, error) {
	db := s.sqlDB()
	if db == nil {
		return []FailedJob{}, nil
	}

	rows, err := db.Query(`SELECT id, queue, COALESCE(last_executed_at, created_at), COALESCE(error, '')
		FROM backlite_tasks_completed
		WHERE succeeded = 0
		ORDER BY COALESCE(last_executed_at, created_at) DESC
		LIMIT ?`, failedJobsLimit)
	if err != nil {
		return nil, errors.Wrap(err, "jobs: could not list the failed tasks")
	}
	defer rows.Close()

	jobs := make([]FailedJob, 0, 8)
	for rows.Next() {
		var (
			job      FailedJob
			executed int64
		)
		if err := rows.Scan(&job.ID, &job.Queue, &executed, &job.Exception); err != nil {
			return nil, errors.Wrap(err, "jobs: could not list the failed tasks")
		}

		job.Connection = ConnectionName
		job.Name = job.Queue
		job.FailedAt = time.Unix(executed, 0).UTC().Format(time.RFC3339)

		jobs = append(jobs, job)
	}

	return jobs, rows.Err()
}

// RetryFailed re-queues one failed task and forgets the failure.
//
// The payload is read back from the completed row, because Backlite retains the
// task body for the tasks that failed (`Retention.Data.OnlyFailed`) — precisely
// so a retry is possible. A row whose body was not kept cannot be retried, and
// saying so is better than re-queueing an empty task that would fail again for a
// different reason.
func (s *Service) RetryFailed(id string) error {
	task, err := s.failedTask(id)
	if err != nil {
		return err
	}

	if _, err := s.Enqueue(task); err != nil {
		return err
	}

	return s.forgetFailed(id)
}

// RetryAllFailed re-queues every failed task, and answers how many moved.
func (s *Service) RetryAllFailed() (int, error) {
	failed, err := s.FailedJobs()
	if err != nil {
		return 0, err
	}

	retried := 0
	for _, job := range failed {
		if err := s.RetryFailed(job.ID); err != nil {
			// One unretryable row (no retained payload) must not stop the
			// rest: an operator pressing "retry all" wants what CAN move to
			// move.
			s.logger.Warn("jobs: a failed task could not be retried",
				"id", job.ID, "queue", job.Queue, "error", err.Error())
			continue
		}
		retried++
	}

	return retried, nil
}

// DeleteFailed forgets one failed task without re-queueing it.
func (s *Service) DeleteFailed(id string) error { return s.forgetFailed(id) }

// failedTask reads a failed row's queue and payload back into a task.
func (s *Service) failedTask(id string) (backlite.Task, error) {
	db := s.sqlDB()
	if db == nil {
		return nil, errors.New("jobs: the queue is not running")
	}

	var (
		queue   string
		payload []byte
	)
	err := db.QueryRow(`SELECT queue, task FROM backlite_tasks_completed WHERE id = ? AND succeeded = 0`, id).
		Scan(&queue, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrFailedTaskNotFound
	}
	if err != nil {
		return nil, errors.Wrap(err, "jobs: could not read the failed task")
	}
	if len(payload) == 0 {
		return nil, ErrFailedTaskUnretryable
	}

	return decodeTask(queue, payload)
}

// decodeTask rebuilds a task from its queue name and stored payload.
//
// Backlite stores the payload and the QUEUE, not the Go type: the queue is what
// says which task the bytes are, which is also why the four queues are the four
// task kinds.
func decodeTask(queue string, payload []byte) (backlite.Task, error) {
	switch queue {
	case QueueEmail:
		task := EmailTask{}
		if err := json.Unmarshal(payload, &task); err != nil {
			return nil, errors.Wrap(err, "jobs: the stored email task is unreadable")
		}
		return task, nil
	case QueueWebhook:
		task := WebhookTask{}
		if err := json.Unmarshal(payload, &task); err != nil {
			return nil, errors.Wrap(err, "jobs: the stored webhook task is unreadable")
		}
		return task, nil
	case QueueMemoLinks:
		task := MemoLinksTask{}
		if err := json.Unmarshal(payload, &task); err != nil {
			return nil, errors.Wrap(err, "jobs: the stored memo-links task is unreadable")
		}
		return task, nil
	case QueueMotionMedia:
		task := MotionMediaTask{}
		if err := json.Unmarshal(payload, &task); err != nil {
			return nil, errors.Wrap(err, "jobs: the stored motion-media task is unreadable")
		}
		return task, nil
	default:
		return nil, errors.Errorf("jobs: the queue %q has no task type", queue)
	}
}

// forgetFailed deletes one failed row.
func (s *Service) forgetFailed(id string) error {
	db := s.sqlDB()
	if db == nil {
		return errors.New("jobs: the queue is not running")
	}

	result, err := db.Exec(`DELETE FROM backlite_tasks_completed WHERE id = ? AND succeeded = 0`, id)
	if err != nil {
		return errors.Wrap(err, "jobs: could not delete the failed task")
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return errors.Wrap(err, "jobs: could not delete the failed task")
	}
	if affected == 0 {
		return ErrFailedTaskNotFound
	}

	return nil
}

// SetPaused replaces the paused set.
//
// The names are matched exactly (`PausedAll` pauses everything), which is
// upstream's model: the panel posts one queue name per switch, and `*` for the
// "all queues" switch. An unknown name is kept rather than dropped — it costs
// nothing, and a queue that is added later inherits the operator's intent.
func (s *Service) SetPaused(queues []string) {
	seen := make(map[string]bool, len(queues))
	paused := make([]string, 0, len(queues))

	for _, queue := range queues {
		queue = strings.TrimSpace(queue)
		if queue == "" || seen[queue] {
			continue
		}
		seen[queue] = true
		paused = append(paused, queue)
	}

	s.mu.Lock()
	previous := s.paused
	s.paused = paused
	s.mu.Unlock()

	s.releaseResumed(previous, paused)
}

// releaseResumed makes a resumed queue's held tasks runnable now.
//
// A held task waits `pausedRequeueDelay` before it looks at the queue again, so
// without this a resume would take up to a minute to be noticed — the operator
// flips the switch and nothing happens, which reads as a broken control. Clearing
// the wait makes every held task of the queue due; a task that was already
// delayed for its own reasons comes back sooner than it planned, which is what
// resuming a queue means.
func (s *Service) releaseResumed(previous, next []string) {
	released := resumedQueues(previous, next)
	if len(released) == 0 {
		return
	}

	db := s.sqlDB()
	if db == nil {
		return
	}

	s.mu.Lock()
	client := s.client
	s.mu.Unlock()

	for _, queue := range released {
		if _, err := db.Exec(`UPDATE backlite_tasks SET wait_until = NULL WHERE queue = ? AND wait_until IS NOT NULL`, queue); err != nil {
			s.logger.Warn("jobs: could not release a resumed queue's held tasks",
				"queue", queue, "error", err.Error())
		}
	}

	if client != nil {
		client.Notify()
	}
}

// resumedQueues returns the queues that were paused and are not any more.
func resumedQueues(previous, next []string) []string {
	wasPaused := func(queue string) bool {
		for _, name := range previous {
			if name == PausedAll || name == queue {
				return true
			}
		}
		return false
	}
	stillPaused := func(queue string) bool {
		for _, name := range next {
			if name == PausedAll || name == queue {
				return true
			}
		}
		return false
	}

	released := make([]string, 0, len(previous))
	for _, queue := range append(QueueNames(), previous...) {
		if queue == PausedAll || !wasPaused(queue) || stillPaused(queue) {
			continue
		}
		if !slices.Contains(released, queue) {
			released = append(released, queue)
		}
	}

	return released
}

// Paused returns a copy of the paused set.
func (s *Service) Paused() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	paused := make([]string, len(s.paused))
	copy(paused, s.paused)
	return paused
}

// isPaused reports whether a queue is paused right now.
func (s *Service) isPaused(queue string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, paused := range s.paused {
		if paused == PausedAll || paused == queue {
			return true
		}
	}

	return false
}

// holdIfPaused re-queues a task whose queue is paused.
//
// It reports whether the task was handled (and must not run now). The attempt
// that saw the pause is not spent: the run succeeds by moving the task aside, so
// a queue paused for an hour does not burn a task's MaxAttempts.
//
// If the re-queue FAILS the error is returned and the caller lets Backlite retry
// the task on its own schedule: running a task during a pause is a breach of the
// operator's instruction, but dropping one is worse.
func (s *Service) holdIfPaused(queue string, task backlite.Task) (bool, error) {
	if !s.isPaused(queue) {
		return false, nil
	}

	s.mu.Lock()
	client := s.client
	s.mu.Unlock()

	if client == nil {
		return false, nil
	}

	if _, err := client.Add(task).Wait(pausedRequeueDelay).Save(); err != nil {
		return false, errors.Wrap(err, "jobs: could not hold a paused task")
	}

	client.Notify()

	s.logger.Debug("jobs: a task is held because its queue is paused", "queue", queue)

	return true, nil
}

// The sentinels the API layer turns into an answer.
var (
	// ErrFailedTaskNotFound means the row is gone (already retried or
	// deleted, or it never failed).
	ErrFailedTaskNotFound = errors.New("jobs: no such failed task")
	// ErrFailedTaskUnretryable means the payload was not retained, so the
	// task cannot be rebuilt.
	ErrFailedTaskUnretryable = errors.New("jobs: the failed task has no retained payload")
)
