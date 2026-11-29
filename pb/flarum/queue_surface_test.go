package flarum

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/jobs"
)

// The queue's admin surface, in upstream Flarum's vocabulary.
//
// The vendored admin application reads the queue from three places — the payload
// (`queueDriver`, `knownQueues`, `pausedQueues`), the Advanced page's pause
// switches (which POST to `/api/queue/pause`) and the dashboard widget (which
// reads `/api/queue/stats` and drills into `/api/queue/failed`) — and this port
// now answers all of them from its own engine (`pb/jobs`).
//
// Before this, the payload said `queueDriver: "sync"`, which told the admin
// application that jobs run inline: the Advanced page showed that notice and hid
// the pause controls, and the dashboard hid the widget entirely — the opposite of
// the truth, since four durable queues were running.

// queueStats decodes a stats answer.
func queueStats(t *testing.T, recorder *httptest.ResponseRecorder) jobs.Stats {
	t.Helper()

	var stats jobs.Stats
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &stats), recorder.Body.String())

	return stats
}

// TestQueue_TheSurfaceIsAdministratorOnly pins the gate on every queue route.
//
// The rows name the tasks of other accounts (a notification id, a memo id), and a
// pause stops work for the whole instance, so a member is refused and a guest is
// not even authenticated.
func TestQueue_TheSurfaceIsAdministratorOnly(t *testing.T) {
	app, handler := newTestForum(t)

	member := testUser(t, app, "queue_member")
	token, err := member.NewAuthToken()
	require.NoError(t, err)
	memberCookies := sessionCookies(token, "csrf-token")

	// A guest browser still carries the CSRF cookie (the SPA is served one on
	// boot), and every write route demands the double submit before it can
	// refuse the caller — so the probe carries it, or it would measure the CSRF
	// middleware instead of the gate.
	guestCookies := []*http.Cookie{{Name: "forum_csrf", Value: "csrf-token"}}

	for _, probe := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/forum/api/queue/stats"},
		{http.MethodGet, "/forum/api/queue/failed"},
		{http.MethodPost, "/forum/api/queue/pause"},
		{http.MethodPost, "/forum/api/queue/failed/retry"},
		{http.MethodPost, "/forum/api/queue/failed/some-id/retry"},
	} {
		anonymous := do(t, handler, probe.method, probe.path, "", guestCookies)
		assert.GreaterOrEqual(t, anonymous.Code, http.StatusUnauthorized,
			"%s %s must refuse an anonymous caller: %s", probe.method, probe.path, anonymous.Body.String())

		refused := do(t, handler, probe.method, probe.path, "", memberCookies)
		assert.Equal(t, http.StatusForbidden, refused.Code,
			"%s %s must refuse a member: %s", probe.method, probe.path, refused.Body.String())
	}
}

// TestQueue_StatsAndFailuresAnswerUpstreamsShape pins the two documents.
func TestQueue_StatsAndFailuresAnswerUpstreamsShape(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)

	stats := queueStats(t, do(t, handler, http.MethodGet, "/forum/api/queue/stats", "", adminCookies))
	assert.Zero(t, stats.Totals.Pending)
	assert.Zero(t, stats.Totals.Failed)

	for _, name := range jobs.QueueNames() {
		assert.Contains(t, stats.Queues, name,
			"the widget names every queue it can pause: %v", stats.Queues)
	}

	failed := do(t, handler, http.MethodGet, "/forum/api/queue/failed", "", adminCookies)
	require.Equal(t, http.StatusOK, failed.Code, failed.Body.String())

	var body struct {
		Data []jobs.FailedJob `json:"data"`
	}
	require.NoError(t, json.Unmarshal(failed.Body.Bytes(), &body))
	assert.Empty(t, body.Data, "an empty list is an ARRAY, not null: the modal renders `body.data`")
	assert.Contains(t, failed.Body.String(), `"data":[]`)
}

// TestQueue_ThePayloadNamesTheRealEngine pins the admin payload.
//
// The vendored admin application branches on `queueDriver`: `sync` means "jobs run
// inline, there is no worker" (no pause controls, no dashboard widget), and any
// other name renders the custom-driver tile plus the per-queue pause switches.
// The port answered `sync` while four durable queues ran, so the queue panel told
// the operator the opposite of the truth and offered no controls.
func TestQueue_ThePayloadNamesTheRealEngine(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)
	payload := adminPayload(t, handler, adminCookies)

	assert.Equal(t, jobs.ConnectionName, payload.QueueDriver,
		"the driver must name the engine the port actually runs")
	assert.NotEqual(t, "sync", payload.QueueDriver)
	assert.ElementsMatch(t, jobs.QueueNames(), payload.KnownQueues,
		"the panel draws one pause switch per known queue")
	assert.Empty(t, payload.PausedQueues)
}

// TestQueue_PausingIsPersistedAndReachesTheDispatcher pins the round trip.
//
// The panel's switch posts one queue name, the setting keeps it across a restart,
// and the running dispatcher learns it immediately — a pause that only took effect
// after a redeploy would look like a control that does nothing.
func TestQueue_PausingIsPersistedAndReachesTheDispatcher(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)

	paused := do(t, handler, http.MethodPost, "/forum/api/queue/pause",
		`{"paused":true,"queue":"`+jobs.QueueEmail+`"}`, adminCookies)
	require.Equal(t, http.StatusOK, paused.Code, paused.Body.String())
	assert.Contains(t, paused.Body.String(), jobs.QueueEmail)

	// The setting is what survives the restart, so it is what the payload and the
	// boot replay read.
	stored := api.PausedQueues(app)
	assert.Equal(t, []string{jobs.QueueEmail}, stored)

	payload := adminPayload(t, handler, adminCookies)
	assert.Equal(t, []string{jobs.QueueEmail}, payload.PausedQueues)

	// Resuming removes it again, and the empty set is stored as `[]` rather than
	// left behind as `["email"]`.
	resumed := do(t, handler, http.MethodPost, "/forum/api/queue/pause",
		`{"paused":false,"queue":"`+jobs.QueueEmail+`"}`, adminCookies)
	require.Equal(t, http.StatusOK, resumed.Code, resumed.Body.String())

	assert.Empty(t, api.PausedQueues(app))

	// A body that names no queue pauses EVERY queue, which is upstream's `*`.
	all := do(t, handler, http.MethodPost, "/forum/api/queue/pause", `{"paused":true}`, adminCookies)
	require.Equal(t, http.StatusOK, all.Code, all.Body.String())
	assert.Equal(t, []string{jobs.PausedAll}, api.PausedQueues(app))
}

// TestQueue_TheForgetRouteDispatchesOnTheOverride pins the POST twin.
//
// The frontend turns a DELETE into a POST carrying `X-HTTP-Method-Override`, and
// PocketBase matches the REAL method before any handler runs — so a route
// registered only for DELETE is unreachable from the admin page.
func TestQueue_TheForgetRouteDispatchesOnTheOverride(t *testing.T) {
	app, handler := newTestForum(t)

	adminCookies := testSuperuser(t, app)

	// A plain POST names no method: the route refuses it rather than guessing.
	plain := do(t, handler, http.MethodPost, "/forum/api/queue/failed/some-id", "", adminCookies)
	assert.Equal(t, http.StatusMethodNotAllowed, plain.Code, plain.Body.String())

	// The override is the DELETE the frontend meant. There is no queue in this
	// process, so the row cannot exist — which is a 404, not a 400.
	overridden := doWithHeaders(t, handler, http.MethodPost, "/forum/api/queue/failed/some-id", "",
		adminCookies, map[string]string{"X-HTTP-Method-Override": http.MethodDelete})
	assert.Equal(t, http.StatusNotFound, overridden.Code, overridden.Body.String())

	// And the real DELETE answers the same way.
	deleted := do(t, handler, http.MethodDelete, "/forum/api/queue/failed/some-id", "", adminCookies)
	assert.Equal(t, http.StatusNotFound, deleted.Code, deleted.Body.String())
}

// TestQueue_TheBootReplayRestoresThePause pins the wiring between the stored
// setting and the dispatcher.
//
// The pause lives in a setting (it must outlive a restart) while the dispatcher
// holds the in-memory copy it consults per task, so the module's mount replays one
// into the other at boot. Without the replay the setting would say "paused" and
// the queue would run anyway — the failure mode where the panel and the engine
// disagree and nothing reports it.
func TestQueue_TheBootReplayRestoresThePause(t *testing.T) {
	app := newTestApp(t)

	// A queue that is installed but not started: `Install` puts the service on the
	// app's store and leaves the dispatcher to `OnServe`, which a test never fires.
	service, err := jobs.Install(app, jobs.Options{})
	require.NoError(t, err)

	// The module's own migrations are what create `forum_settings`, so the module
	// is built first and the setting written afterwards — before the mount, which
	// is what replays it.
	module, err := newModule(app, Options{BasePath: DefaultBasePath, Logger: slogDiscard()})
	require.NoError(t, err)
	require.NoError(t, module.boot(context.Background()))

	repo := testRepo(t, app)
	require.NoError(t, repo.SaveSetting(api.SettingQueuePaused, `["`+jobs.QueueEmail+`"]`, ""))

	r := newTestRouter(t, app)
	require.NoError(t, module.mount(r))

	assert.Equal(t, []string{jobs.QueueEmail}, service.Paused(),
		"the mount must replay the stored pause into the dispatcher")
}
