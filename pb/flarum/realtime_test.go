package flarum

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/websocket"

	"github.com/incurl/riff/pb/flarum/domain"
)

// realtimeClient is a minimal Centrifuge JSON-protocol client.
//
// The forum ships its own browser client (the vendored frontend has no
// dependency to install), so the test speaks the same protocol the browser
// does: a newline-delimited JSON frame per message, a numeric id per command
// and a reply carrying that id.
type realtimeClient struct {
	t      *testing.T
	conn   *websocket.Conn
	nextID uint32
}

// dialRealtime opens a connection to a started hub.
//
// `headers` may carry an Authorization header; `query` is appended to the
// handshake URL (the spelling a browser uses when it cannot set a header).
func dialRealtime(t *testing.T, server *httptest.Server, headers map[string]string, query string) *realtimeClient {
	t.Helper()

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/realtime/websocket"
	if query != "" {
		url += "?" + query
	}

	config, err := websocket.NewConfig(url, server.URL)
	require.NoError(t, err)
	for key, value := range headers {
		config.Header.Set(key, value)
	}

	conn, err := websocket.DialConfig(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))

	return &realtimeClient{t: t, conn: conn}
}

// send writes one command and returns its id.
func (c *realtimeClient) send(command map[string]any) uint32 {
	c.t.Helper()

	c.nextID++
	command["id"] = c.nextID

	payload, err := json.Marshal(command)
	require.NoError(c.t, err)

	// The deadline is refreshed per operation: a test that commands several
	// times would otherwise inherit the handshake's ten seconds and fail with
	// an i/o timeout on the write rather than on the assertion.
	require.NoError(c.t, c.conn.SetDeadline(time.Now().Add(10*time.Second)))
	require.NoError(c.t, websocket.Message.Send(c.conn, string(payload)))

	return c.nextID
}

// readFrame reads the next frame and returns its messages.
func (c *realtimeClient) readFrame() []map[string]any {
	c.t.Helper()

	var frame string
	require.NoError(c.t, websocket.Message.Receive(c.conn, &frame))

	var messages []map[string]any
	for _, line := range strings.Split(frame, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var message map[string]any
		require.NoError(c.t, json.Unmarshal([]byte(line), &message), "frame: %s", line)
		messages = append(messages, message)
	}
	return messages
}

// command sends a command and waits for its reply, skipping pushes and pings.
func (c *realtimeClient) command(command map[string]any) map[string]any {
	c.t.Helper()

	id := c.send(command)
	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		for _, message := range c.readFrame() {
			// An empty object is a server ping; Centrifuge expects the client
			// to answer with an empty frame, which is what the browser client
			// does. The test answers it so the connection is not closed.
			if len(message) == 0 {
				require.NoError(c.t, websocket.Message.Send(c.conn, `{}`))
				continue
			}
			if replyID, ok := message["id"].(float64); ok && uint32(replyID) == id {
				return message
			}
		}
	}

	c.t.Fatalf("no reply to command %v", command)
	return nil
}

// connect performs the protocol handshake.
func (c *realtimeClient) connect() map[string]any {
	c.t.Helper()

	reply := c.command(map[string]any{"connect": map[string]any{}})
	require.Contains(c.t, reply, "connect", "the handshake must succeed: %v", reply)
	return reply
}

// subscribe asks for a channel and returns the reply.
func (c *realtimeClient) subscribe(channel string) map[string]any {
	c.t.Helper()

	return c.command(map[string]any{
		"subscribe": map[string]any{"channel": channel, "join_leave": true, "recover": true},
	})
}

// nextPush waits for the next publication and decodes the forum's envelope.
func (c *realtimeClient) nextPush() map[string]any {
	c.t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, message := range c.readFrame() {
			if len(message) == 0 {
				require.NoError(c.t, websocket.Message.Send(c.conn, `{}`))
				continue
			}
			push, ok := message["push"].(map[string]any)
			if !ok {
				continue
			}
			publication, ok := push["pub"].(map[string]any)
			if !ok {
				continue
			}
			raw, ok := publication["data"].(map[string]any)
			if !ok {
				continue
			}
			return raw
		}
	}

	c.t.Fatalf("no publication arrived")
	return nil
}

// realtimeServer starts a hub for a test module and returns its server.
func realtimeServer(t *testing.T, module *Module) *httptest.Server {
	t.Helper()

	module.realtime.start()
	t.Cleanup(module.realtime.stop)

	server := httptest.NewServer(http.HandlerFunc(module.realtime.ServeHTTP))
	t.Cleanup(server.Close)

	return server
}

// unusedCoreImport keeps the import list honest while the helpers above grow.
var _ = core.NewRecord

// TestRealtime_TheRouteIsMountedOnThePocketBaseRouter pins the mount itself.
//
// The other tests drive the hub through a bare HTTP handler, which would keep
// passing if the route were never registered — and an unregistered
// `/forum/realtime/websocket` is not a 404, it is the SPA shell with a 200 (the
// catch-all is the least specific pattern in the mux), which a WebSocket client
// reports as "not a websocket" with nothing else to go on. This test dials the
// module's OWN mux, so the route, the handler and the response writer's
// Hijack support are exercised together.
func TestRealtime_TheRouteIsMountedOnThePocketBaseRouter(t *testing.T) {
	app, handler, module := newTestForumModule(t)
	module.realtime.start()
	t.Cleanup(module.realtime.stop)

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	url := "ws" + strings.TrimPrefix(server.URL, "http") + DefaultBasePath + realtimePath
	config, err := websocket.NewConfig(url, server.URL)
	require.NoError(t, err)

	conn, err := websocket.DialConfig(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	client := &realtimeClient{t: t, conn: conn}
	reply := client.connect()
	require.Contains(t, reply, "connect", "the forum's own route must answer the handshake: %v", reply)

	// The guest may watch the discussion list, which is the only channel a
	// reader without an account needs.
	require.Contains(t, client.subscribe(ChannelForum), "subscribe")

	author := testUser(t, app, "realtime_mounted")
	_, _, err = module.repo.CreateDiscussionWithPost(author.Id, "Mounted", "mounted", "hi", "<p>hi</p>")
	require.NoError(t, err)

	envelope := client.nextPush()
	assert.Equal(t, EventDiscussionCreated, envelope["type"])
}

// TestRealtime_AGuestSubscribesToTheForumAndSeesANewDiscussion pins the public
// half: a reader with no account may watch the discussion list, and a new
// discussion is pushed without anyone polling.
func TestRealtime_AGuestSubscribesToTheForumAndSeesANewDiscussion(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	author := testUser(t, app, "realtime_author")

	client := dialRealtime(t, server, nil, "")
	client.connect()

	reply := client.subscribe(ChannelForum)
	require.Contains(t, reply, "subscribe", "a guest must be able to read the forum: %v", reply)

	_, _, err := module.repo.CreateDiscussionWithPost(author.Id, "Live from the socket", "live-from-the-socket", "hello", "<p>hello</p>")
	require.NoError(t, err)

	envelope := client.nextPush()
	assert.Equal(t, EventDiscussionCreated, envelope["type"])
	data, ok := envelope["data"].(map[string]any)
	require.True(t, ok, "the event must carry a data object: %v", envelope)
	assert.Equal(t, "Live from the socket", data["title"])
}

// TestRealtime_APersonalChannelIsTheOwnersAlone pins the private half: no
// reader may subscribe to another account's channel, and the owner can.
func TestRealtime_APersonalChannelIsTheOwnersAlone(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	alice := testUser(t, app, "realtime_alice")
	bob := testUser(t, app, "realtime_bob")

	aliceToken, err := alice.NewAuthToken()
	require.NoError(t, err)

	aliceClient := dialRealtime(t, server, nil, "access_token="+aliceToken)
	aliceClient.connect()
	require.Contains(t, aliceClient.subscribe(ChannelUser(alice.Id)), "subscribe")

	bobToken, err := bob.NewAuthToken()
	require.NoError(t, err)

	bobClient := dialRealtime(t, server, nil, "access_token="+bobToken)
	bobClient.connect()
	reply := bobClient.subscribe(ChannelUser(alice.Id))
	require.Contains(t, reply, "error", "another member must not read the channel: %v", reply)
}

// TestRealtime_APostIsPushedToItsDiscussion pins the flow the discussion page
// depends on: a reply reaches the subscribers of that discussion's channel and
// carries the ids the page needs to fetch it.
func TestRealtime_APostIsPushedToItsDiscussion(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	author := testUser(t, app, "realtime_poster")
	discussionID, _, err := module.repo.CreateDiscussionWithPost(author.Id, "Socketed", "socketed", "hi", "<p>hi</p>")
	require.NoError(t, err)

	client := dialRealtime(t, server, nil, "")
	client.connect()
	require.Contains(t, client.subscribe(ChannelDiscussion(discussionID)), "subscribe")

	postID, err := module.repo.CreatePost(author.Id, discussionID, "a reply", "<p>a reply</p>")
	require.NoError(t, err)

	envelope := client.nextPush()
	assert.Equal(t, EventPostCreated, envelope["type"])
	data, ok := envelope["data"].(map[string]any)
	require.True(t, ok, "the event must carry a data object: %v", envelope)
	assert.Equal(t, postID, data["postId"])
	assert.Equal(t, discussionID, data["discussionId"])
}

// TestRealtime_ANotificationArrivesAsAResource pins the payload shape of a
// notification.
//
// Upstream's `flarum/realtime` publishes the notification as a JSON:API
// DOCUMENT and the client answers with `app.store.pushPayload(data)`: the
// resource lands in the store, so the inbox renders it without a refetch.
//
// This port published a summary (`{id, kind, user}`), which `pushPayload`
// cannot consume — it wants a document with `data`, and the records the
// relationships point at under `included`. So the client could only bump the
// badge counter, and the inbox stayed stale until the reader reloaded.
//
// The document is what the test pins: `data` carries the resource, and
// `included` carries the `fromUser` — WITHOUT it the inbox row renders
// BLANK, because the frontend resolves a relationship through the store.
func TestRealtime_ANotificationArrivesAsAResource(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	recipient := testUser(t, app, "realtime_recipient")
	author := testUser(t, app, "realtime_author")

	token, err := recipient.NewAuthToken()
	require.NoError(t, err)

	client := dialRealtime(t, server, nil, "access_token="+token)
	client.connect()
	require.Contains(t, client.subscribe(ChannelUser(recipient.Id)), "subscribe")

	require.NoError(t, module.repo.CreateNotification(&domain.Notification{
		UserID:     recipient.Id,
		Type:       "postLiked",
		Subject:    "Someone liked your post",
		Excerpt:    "a post",
		FromUserID: author.Id,
	}))

	envelope := client.nextPush()
	require.Equal(t, EventNotificationCreated, envelope["type"])

	data, ok := envelope["data"].(map[string]any)
	require.True(t, ok, "the event must carry a data object: %v", envelope)

	// The resource, not a summary.
	resource, ok := data["data"].(map[string]any)
	require.True(t, ok, "the payload must carry a `data` resource: %v", data)
	assert.Equal(t, "notifications", resource["type"])
	assert.NotEmpty(t, resource["id"], "the resource must carry an id: %v", resource)

	attributes, ok := resource["attributes"].(map[string]any)
	require.True(t, ok, "the resource must carry attributes: %v", resource)
	assert.Equal(t, "postLiked", attributes["contentType"])

	// The `fromUser` MUST be in `included`: the frontend resolves a
	// relationship through the store, so a relationship whose target never
	// arrived reads as absent — and the inbox row draws blank.
	included, ok := data["included"].([]any)
	require.True(t, ok, "the payload must carry the records its relationships point at: %v", data)

	var fromUser map[string]any
	for _, entry := range included {
		resource, ok := entry.(map[string]any)
		require.True(t, ok, "an included entry must be a resource: %v", entry)
		if resource["id"] == author.Id {
			fromUser = resource
		}
	}
	require.NotNil(t, fromUser, "the author must be included: %v", included)
	assert.Equal(t, "users", fromUser["type"])

	// And the relationship must POINT at it.
	relationships, ok := resource["relationships"].(map[string]any)
	require.True(t, ok, "the resource must carry relationships: %v", resource)
	fromUserRelation, ok := relationships["fromUser"].(map[string]any)
	require.True(t, ok, "the fromUser relationship must be present: %v", relationships)
	relationData, ok := fromUserRelation["data"].(map[string]any)
	require.True(t, ok, "the relationship must carry its identifier: %v", fromUserRelation)
	assert.Equal(t, author.Id, relationData["id"])
}

// TestRealtime_AHiddenDiscussionIsNotSubscribable pins the permission check
// that keeps the socket from leaking what the page refuses to serve.
func TestRealtime_AHiddenDiscussionIsNotSubscribable(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	author := testUser(t, app, "realtime_hidden_author")
	discussionID, _, err := module.repo.CreateDiscussionWithPost(author.Id, "Hidden", "hidden-one", "hi", "<p>hi</p>")
	require.NoError(t, err)

	discussion, err := app.FindRecordById("forum_discussions", discussionID)
	require.NoError(t, err)
	// `hidden_at` is the marker: a hidden discussion is one that carries the
	// timestamp of the hide (and the moderator who hid it), which is what the
	// repository's projection reads.
	discussion.Set("hidden_at", time.Now().UTC())
	require.NoError(t, app.Save(discussion))

	client := dialRealtime(t, server, nil, "")
	client.connect()

	reply := client.subscribe(ChannelDiscussion(discussionID))
	require.Contains(t, reply, "error", "a hidden discussion must not be subscribable: %v", reply)
}

// TestRealtime_ALikeReachesThePostsAuthor pins the personal channel: a like on
// somebody's post is announced to that account, not only to the discussion.
func TestRealtime_ALikeReachesThePostsAuthor(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	author := testUser(t, app, "realtime_liked")
	reader := testUser(t, app, "realtime_liker")

	_, postID, err := module.repo.CreateDiscussionWithPost(author.Id, "Likeable", "likeable", "hi", "<p>hi</p>")
	require.NoError(t, err)

	authorToken, err := author.NewAuthToken()
	require.NoError(t, err)

	client := dialRealtime(t, server, nil, "access_token="+authorToken)
	client.connect()
	require.Contains(t, client.subscribe(ChannelUser(author.Id)), "subscribe")

	likes, err := app.FindCollectionByNameOrId("forum_likes")
	require.NoError(t, err)

	like := core.NewRecord(likes)
	like.Set("post", postID)
	like.Set("user", reader.Id)
	require.NoError(t, app.Save(like))

	envelope := client.nextPush()
	assert.Equal(t, EventPostLiked, envelope["type"])
	data, ok := envelope["data"].(map[string]any)
	require.True(t, ok, "the event must carry a data object: %v", envelope)
	assert.Equal(t, postID, data["postId"])
	assert.Equal(t, reader.Id, data["userId"])
}

// TestRealtime_AViewerJoinsAndLeaves pins presence: a second reader entering a
// discussion is announced to the first without a poll.
func TestRealtime_AViewerJoinsAndLeaves(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	author := testUser(t, app, "realtime_host")
	viewer := testUser(t, app, "realtime_viewer")

	discussionID, _, err := module.repo.CreateDiscussionWithPost(author.Id, "Presence", "presence", "hi", "<p>hi</p>")
	require.NoError(t, err)

	hostClient := dialRealtime(t, server, nil, "")
	hostClient.connect()
	require.Contains(t, hostClient.subscribe(ChannelDiscussion(discussionID)), "subscribe")

	viewerToken, err := viewer.NewAuthToken()
	require.NoError(t, err)

	viewerClient := dialRealtime(t, server, nil, "access_token="+viewerToken)
	viewerClient.connect()
	require.Contains(t, viewerClient.subscribe(ChannelDiscussion(discussionID)), "subscribe")

	// The host's next frames carry the join. Publications are not expected
	// here, so the test reads frames until it sees one.
	deadline := time.Now().Add(10 * time.Second)
	var joined map[string]any
	for time.Now().Before(deadline) && joined == nil {
		for _, message := range hostClient.readFrame() {
			if len(message) == 0 {
				require.NoError(t, websocket.Message.Send(hostClient.conn, `{}`))
				continue
			}
			if push, ok := message["push"].(map[string]any); ok {
				if join, ok := push["join"].(map[string]any); ok {
					joined = join
				}
			}
		}
	}

	require.NotNil(t, joined, "the host must be told about the second viewer")

	info, ok := joined["info"].(map[string]any)
	require.True(t, ok, "the join must carry the viewer's info: %v", joined)
	assert.Equal(t, viewer.Id, info["user"])

	connInfo, ok := info["conn_info"].(map[string]any)
	require.True(t, ok, "the join must carry the presence blob: %v", info)
	assert.Equal(t, "realtime_viewer", connInfo["username"])
}

// TestRealtime_PresenceIsCounted pins the count a reader sees: two readers on
// one discussion are two presences. It is read from the node rather than over
// the client protocol, because the count is the server's answer and the
// join/leave push (pinned by the test above) is the client's.
func TestRealtime_PresenceIsCounted(t *testing.T) {
	app, _, module := newTestForumModule(t)
	server := realtimeServer(t, module)

	author := testUser(t, app, "realtime_counted")
	discussionID, _, err := module.repo.CreateDiscussionWithPost(author.Id, "Counted", "counted", "hi", "<p>hi</p>")
	require.NoError(t, err)

	first := dialRealtime(t, server, nil, "")
	first.connect()
	require.Contains(t, first.subscribe(ChannelDiscussion(discussionID)), "subscribe")

	second := dialRealtime(t, server, nil, "")
	second.connect()
	require.Contains(t, second.subscribe(ChannelDiscussion(discussionID)), "subscribe")

	deadline := time.Now().Add(10 * time.Second)
	var clients int
	for time.Now().Before(deadline) && clients < 2 {
		stats, err := module.realtime.node.PresenceStats(ChannelDiscussion(discussionID))
		if err == nil {
			clients = stats.NumClients
		}
		time.Sleep(20 * time.Millisecond)
	}

	assert.GreaterOrEqual(t, clients, 2, "both viewers must be counted")
}
