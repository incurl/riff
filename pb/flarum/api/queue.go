package api

import (
	"encoding/json"
	"net/http"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/incurl/riff/pb/jobs"
)

// The queue's admin surface, in upstream Flarum's vocabulary.
//
// Upstream's admin application reaches the queue through five paths beneath the
// API URL, and these shapes are what its vendored components read
// (`QueueWidget.tsx`, `FailedJobsModal.tsx`, and the pause switches on
// `AdvancedPage.tsx`):
//
//	GET    /api/queue/stats              { totals: {pending,reserved,failed}, queues: {<name>: {pending,reserved}} }
//	GET    /api/queue/failed             { data: [{id, connection, queue, name, failed_at, exception}] }
//	POST   /api/queue/failed/retry       retry every failed task
//	POST   /api/queue/failed/{id}/retry  retry one
//	DELETE /api/queue/failed/{id}        forget one (+ the POST twin)
//	POST   /api/queue/pause              { paused: bool, queue: string } — `*` means every queue
//
// Every one of them is ADMIN-ONLY, which is upstream's rule too: the rows name
// the tasks of other accounts (a notification id, a memo id), and a pause stops
// work for the whole instance.
//
// The engine is `pb/jobs`; this file is only the wire.
const (
	// SettingQueuePaused is the forum setting that holds the paused queues.
	//
	// Upstream keeps pause state in its cache, which a restart clears. A
	// setting survives one, and a paused mail queue that resumed itself because
	// the process was redeployed would be a surprise the operator did not ask
	// for.
	SettingQueuePaused = "queue_paused"
)

// queueStatsHandler serves GET /api/queue/stats.
func (s *Server) queueStatsHandler(e *core.RequestEvent) error {
	if _, err := s.requireAdmin(e, "You are not allowed to see the queue."); err != nil {
		return fail(e, err)
	}

	service := jobs.FromApp(e.App)
	if service == nil {
		// No queue in this process: zeros are the truth, and the widget can
		// still render — with every known queue named, so the panel's
		// per-queue switches keep their labels.
		return e.JSON(http.StatusOK, jobs.EmptyStats())
	}

	stats, err := service.Stats()
	if err != nil {
		return fail(e, errInternal("The queue could not be read.", err))
	}

	return e.JSON(http.StatusOK, stats)
}

// queueFailedHandler serves GET /api/queue/failed.
func (s *Server) queueFailedHandler(e *core.RequestEvent) error {
	if _, err := s.requireAdmin(e, "You are not allowed to see the queue's failures."); err != nil {
		return fail(e, err)
	}

	failed := []jobs.FailedJob{}

	if service := jobs.FromApp(e.App); service != nil {
		list, err := service.FailedJobs()
		if err != nil {
			return fail(e, errInternal("The queue's failures could not be read.", err))
		}
		if list != nil {
			failed = list
		}
	}

	return e.JSON(http.StatusOK, map[string]any{"data": failed})
}

// queueRetryHandler serves POST /api/queue/failed/{id}/retry.
func (s *Server) queueRetryHandler(e *core.RequestEvent) error {
	if _, err := s.requireAdmin(e, "You are not allowed to retry the queue's tasks."); err != nil {
		return fail(e, err)
	}

	service := jobs.FromApp(e.App)
	if service == nil {
		return fail(e, errNotFound("That failed task does not exist."))
	}

	if err := service.RetryFailed(e.Request.PathValue("id")); err != nil {
		return fail(e, queueFailureAnswer(err))
	}

	return s.writeEmpty(e, http.StatusNoContent)
}

// queueRetryAllHandler serves POST /api/queue/failed/retry.
func (s *Server) queueRetryAllHandler(e *core.RequestEvent) error {
	if _, err := s.requireAdmin(e, "You are not allowed to retry the queue's tasks."); err != nil {
		return fail(e, err)
	}

	if service := jobs.FromApp(e.App); service != nil {
		if _, err := service.RetryAllFailed(); err != nil {
			return fail(e, errInternal("The queue's failures could not be retried.", err))
		}
	}

	return s.writeEmpty(e, http.StatusNoContent)
}

// queueForgetHandler serves DELETE /api/queue/failed/{id} and its POST twin.
//
// The twin exists for the reason every other write route has one: the frontend
// turns a DELETE into a POST carrying `X-HTTP-Method-Override`, and PocketBase
// matches the REAL method before any handler runs.
func (s *Server) queueForgetHandler(e *core.RequestEvent) error {
	if EffectiveMethod(e) != http.MethodDelete {
		return WriteMethodError(e, RequireMethod(e, http.MethodDelete))
	}

	if _, err := s.requireAdmin(e, "You are not allowed to delete the queue's tasks."); err != nil {
		return fail(e, err)
	}

	service := jobs.FromApp(e.App)
	if service == nil {
		return fail(e, errNotFound("That failed task does not exist."))
	}

	if err := service.DeleteFailed(e.Request.PathValue("id")); err != nil {
		return fail(e, queueFailureAnswer(err))
	}

	return s.writeEmpty(e, http.StatusNoContent)
}

// queuePauseHandler serves POST /api/queue/pause.
//
// The body is upstream's `{paused: bool, queue: string}`, and the state is
// persisted in a SETTING so it survives a restart: the dispatcher holds the
// in-memory copy, and every boot replays it from here (see the module's mount).
func (s *Server) queuePauseHandler(e *core.RequestEvent) error {
	actor, err := s.requireAdmin(e, "You are not allowed to pause the queue.")
	if err != nil {
		return fail(e, err)
	}

	var body struct {
		Paused bool   `json:"paused"`
		Queue  string `json:"queue"`
	}
	if err := json.NewDecoder(e.Request.Body).Decode(&body); err != nil {
		return fail(e, errValidation("The pause request could not be read."))
	}

	queue := body.Queue
	if queue == "" {
		queue = jobs.PausedAll
	}

	paused := setPaused(PausedQueues(e.App), queue, body.Paused)

	document, err := json.Marshal(paused)
	if err != nil {
		return fail(e, errInternal("The queue could not be paused.", err))
	}

	// `settingsUpdatedBy`, not `actor.ID()`: the updated_by column is a relation to
	// `users`, and the administrator is a `_superusers` record — writing an id the
	// users collection does not hold fails relation validation, which would make
	// every pause fail for the only account allowed to perform one.
	if err := s.repo.SaveSetting(SettingQueuePaused, string(document), settingsUpdatedBy(actor)); err != nil {
		return fail(e, errInternal("The queue could not be paused.", err))
	}

	// The live dispatcher learns it now; without this the setting would only
	// take effect after a restart.
	if service := jobs.FromApp(e.App); service != nil {
		service.SetPaused(paused)
	}

	return e.JSON(http.StatusOK, map[string]any{"pausedQueues": paused})
}

// PausedQueues reads the paused set from the forum's settings.
//
// The column is a PocketBase JSON field, so the document can arrive as a
// `types.JSONRaw` (a `[]byte` of JSON), as a plain string, or — in a test — as a
// Go slice. All of them are accepted, because a reader that handled only one
// would report an empty set and silently unpause everything.
func PausedQueues(app core.App) []string {
	collection, err := app.FindCollectionByNameOrId("forum_settings")
	if err != nil {
		return nil
	}

	record, err := app.FindFirstRecordByFilter(collection, "key = {:key}",
		map[string]any{"key": SettingQueuePaused})
	if err != nil {
		return nil
	}

	var paused []string

	switch value := record.Get("value").(type) {
	case string:
		_ = json.Unmarshal([]byte(value), &paused)
	case types.JSONRaw:
		_ = json.Unmarshal(value, &paused)
	case []byte:
		_ = json.Unmarshal(value, &paused)
	case []string:
		paused = value
	default:
		// Anything else (a number, an object, a malformed row) is read as
		// "nothing is paused": the dispatcher must keep running rather than
		// stop every queue because a setting was written by hand.
		paused = nil
	}

	return paused
}

// setPaused adds or removes one queue name, keeping the order stable.
func setPaused(paused []string, queue string, value bool) []string {
	next := make([]string, 0, len(paused)+1)

	found := false
	for _, name := range paused {
		if name == queue {
			found = true
			if !value {
				continue
			}
		}
		next = append(next, name)
	}

	if value && !found {
		next = append(next, queue)
	}

	return next
}

// queueFailureAnswer maps the engine's sentinels onto service errors.
//
// It returns the error and the CALLER renders it: `fail` is the package's one
// rendering path, and a handler that answered on the helper's behalf would have
// to know which request it belongs to.
func queueFailureAnswer(err error) *apiError {
	switch {
	case errors.Is(err, jobs.ErrFailedTaskNotFound):
		return errNotFound("That failed task does not exist.")
	case errors.Is(err, jobs.ErrFailedTaskUnretryable):
		return errValidation("That task's payload was not retained, so it cannot be retried.")
	default:
		return errInternal("The queue's task could not be changed.", err)
	}
}
