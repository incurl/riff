package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mikestefanello/backlite"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/incurl/riff/internal/testutil"

	_ "github.com/incurl/riff/pb/migrations"
)

// emailWorkerFunc adapts a function to the EmailWorker seam.
type emailWorkerFunc func(context.Context, string, string) error

// DeliverNotificationEmail implements EmailWorker.
func (f emailWorkerFunc) DeliverNotificationEmail(ctx context.Context, id, collection string) error {
	return f(ctx, id, collection)
}

// webhookWorkerFunc adapts a function to the WebhookWorker seam.
type webhookWorkerFunc func(context.Context, string) (time.Duration, error)

// DeliverWebhook implements WebhookWorker.
func (f webhookWorkerFunc) DeliverWebhook(ctx context.Context, id string) (time.Duration, error) {
	return f(ctx, id)
}

// newQueueApp boots a test app with the queue started.
func newQueueApp(t *testing.T, workers Workers) *Service {
	t.Helper()

	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	service, err := Install(app, Options{Workers: workers})
	require.NoError(t, err)

	require.NoError(t, service.start(Options{Workers: workers}))
	t.Cleanup(service.stop)

	return service
}

// waitForStatus polls a task's state until it reaches the wanted one.
//
// A test is allowed to poll: the queue's own "no polling" rule is about the
// production dispatcher, which is woken by Notify.
func waitForStatus(t *testing.T, service *Service, taskID string, want backlite.TaskStatus) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, err := service.Status(context.Background(), taskID)
		require.NoError(t, err)
		if status == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	status, err := service.Status(context.Background(), taskID)
	require.NoError(t, err)
	t.Fatalf("task %s did not reach status %d (last: %d)", taskID, want, status)
}

// newQueueAppWithApp boots a test app with the queue started and returns both.
func newQueueAppWithApp(t *testing.T, workers Workers) (*Service, core.App) {
	t.Helper()

	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	service, err := Install(app, Options{Workers: workers})
	require.NoError(t, err)

	require.NoError(t, service.start(Options{Workers: workers}))
	t.Cleanup(service.stop)

	return service, app
}

// TestService_TheDashboardIsAdministratorOnly pins the dashboard's gate.
//
// Its rows name the accounts a task concerns (a notification id, a memo id), so
// it is not a public surface: an anonymous caller is refused, and a superuser
// sees the queue.
func TestService_TheDashboardIsAdministratorOnly(t *testing.T) {
	service, app := newQueueAppWithApp(t, Workers{})

	r := router.NewRouter[*core.RequestEvent](func(w http.ResponseWriter, req *http.Request) (*core.RequestEvent, router.EventCleanupFunc) {
		// The app's own auth middleware (`apis`' `loadAuthToken`, registered
		// by default on every route) is what fills `e.Auth` in production;
		// this hand-built router has to do the same or the middleware under
		// test would see an anonymous caller for everybody.
		event := &core.RequestEvent{App: app, Response: w, Request: req}
		if token := req.Header.Get("Authorization"); token != "" {
			if record, err := app.FindAuthRecordByToken(token, core.TokenTypeAuth); err == nil {
				event.Auth = record
			}
		}
		return event, nil
	})
	service.mountDashboard(r, Options{BasePath: "/forum"})

	mux, err := r.BuildMux()
	require.NoError(t, err)

	// Anonymous.
	anonymous := httptest.NewRecorder()
	mux.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/forum/queue", nil))
	assert.GreaterOrEqual(t, anonymous.Code, http.StatusUnauthorized, "an anonymous caller must not read the queue")

	// A superuser: PocketBase's own token, which is the credential the admin
	// UI already holds.
	superusers, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	require.NoError(t, err)

	admin := core.NewRecord(superusers)
	admin.Set("email", "queue-admin@example.com")
	admin.Set("password", "queueadminpass")
	require.NoError(t, app.Save(admin))

	token, err := admin.NewAuthToken()
	require.NoError(t, err)

	request := httptest.NewRequest(http.MethodGet, "/forum/queue", nil)
	request.Header.Set("Authorization", token)
	authorized := httptest.NewRecorder()
	mux.ServeHTTP(authorized, request)
	assert.Equal(t, http.StatusOK, authorized.Code)
	assert.Contains(t, authorized.Body.String(), "Backlite", "the dashboard should render the queue's own UI")

	// The query-string spelling, which is the one a browser can actually use:
	// a plain navigation cannot carry an Authorization header.
	viaQuery := httptest.NewRecorder()
	mux.ServeHTTP(viaQuery, httptest.NewRequest(http.MethodGet, "/forum/queue?access_token="+token, nil))
	assert.Equal(t, http.StatusOK, viaQuery.Code, "an administrator must be able to open the dashboard in a browser")
}

// TestService_InstallsTheSchemaAndRunsATask pins the whole engine: the schema
// lands in PocketBase's own SQLite database, an enqueued task is picked up
// without a poll, and the worker sees the payload it was given.
func TestService_InstallsTheSchemaAndRunsATask(t *testing.T) {
	var seen atomic.Value

	service := newQueueApp(t, Workers{
		Email: emailWorkerFunc(func(_ context.Context, id, _ string) error {
			seen.Store(id)
			return nil
		}),
	})

	db := service.sqlDB()
	require.NotNil(t, db)

	// The two tables Backlite owns, in the instance's own database.
	for _, table := range []string{"backlite_tasks", "backlite_tasks_completed"} {
		var name string
		err := db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name)
		require.NoError(t, err, "the %s table must exist", table)
		assert.Equal(t, table, name)
	}

	taskID, err := service.Enqueue(EmailTask{NotificationID: "notification-1"})
	require.NoError(t, err)
	require.NotEmpty(t, taskID)

	waitForStatus(t, service, taskID, backlite.TaskStatusSuccess)

	assert.Equal(t, "notification-1", seen.Load())
}

// TestService_AFailingTaskIsRecordedWithItsError pins the failure half: a
// worker's error does not crash the dispatcher, and the reason is readable
// afterwards (that is what the dashboard shows the operator).
func TestService_AFailingTaskIsRecordedWithItsError(t *testing.T) {
	service := newQueueApp(t, Workers{
		Webhook: webhookWorkerFunc(func(context.Context, string) (time.Duration, error) {
			return 0, assert.AnError
		}),
	})

	taskID, err := service.Enqueue(WebhookTask{DeliveryID: "delivery-1"})
	require.NoError(t, err)

	waitForStatus(t, service, taskID, backlite.TaskStatusFailure)

	var recordedErr sql.NullString
	err = service.sqlDB().
		QueryRow("SELECT error FROM backlite_tasks_completed WHERE id = ?", taskID).
		Scan(&recordedErr)
	require.NoError(t, err)
	require.True(t, recordedErr.Valid)
	assert.Contains(t, recordedErr.String, assert.AnError.Error())
}

// TestService_AWebhookDeliveryReschedulesItself pins the retry contract: the
// delivery row owns the schedule, so the worker's returned duration enqueues
// the same task again — with the new attempt visible to the operator rather
// than hidden inside the queue.
func TestService_AWebhookDeliveryReschedulesItself(t *testing.T) {
	var runs atomic.Int32

	service := newQueueApp(t, Workers{
		Webhook: webhookWorkerFunc(func(context.Context, string) (time.Duration, error) {
			if runs.Add(1) < 2 {
				return 20 * time.Millisecond, nil
			}
			return 0, nil
		}),
	})

	_, err := service.Enqueue(WebhookTask{DeliveryID: "delivery-2"})
	require.NoError(t, err)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 2 {
		time.Sleep(20 * time.Millisecond)
	}

	assert.Equal(t, int32(2), runs.Load(), "the worker must run again after the retry delay")
}

// TestEnqueue_WithoutAQueueIsANoOp pins the state a bare test app is in: no
// installed queue must not be an error, because a memo save is allowed to
// succeed in a test that never installed one.
func TestEnqueue_WithoutAQueueIsANoOp(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	assert.Nil(t, FromApp(app))
	assert.NoError(t, EnqueueEmail(app, "notifications", "notification-1"))
	assert.NoError(t, EnqueueWebhook(app, "delivery-1"))
}
