package flarum

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/repository"
	"github.com/incurl/riff/pb/flarum/session"
)

// realtimePath is where the WebSocket endpoint is mounted, beneath the
// module's base path: `/forum/realtime/websocket`.
const realtimePath = "/realtime/websocket"

// Channel names.
//
// The namespace is the contract with the frontend: a client subscribes to a
// channel and receives a typed event, and the three families below are the
// only channels the server will authorize.
const (
	// ChannelForum carries changes to the discussion list: a discussion was
	// created, renamed, hidden, tagged or replied to.
	ChannelForum = "forum"
	// ChannelAnnouncement is the instance-wide broadcast channel. It is
	// authorized like the forum channel so an operator (or a future
	// announcement plugin) has a stable name to publish on; nothing publishes
	// on it today.
	ChannelAnnouncement = "global:announcement"
	// channelDiscussionPrefix prefixes a single discussion's channel.
	channelDiscussionPrefix = "discussion:"
	// channelUserPrefix prefixes a single account's channel.
	channelUserPrefix = "user:"
)

// ChannelDiscussion returns the channel for one discussion.
func ChannelDiscussion(id string) string { return channelDiscussionPrefix + id }

// ChannelUser returns the channel for one account's private events.
func ChannelUser(id string) string { return channelUserPrefix + id }

// Realtime event types.
//
// The payload is always `{"type": …, "data": {…}}`. The frontend switches on
// the type and decides how to react; the data carries the ids it needs to
// revalidate precisely rather than reloading a page. A type is a stable public
// contract — a rename silently stops every client from reacting.
const (
	// EventPostCreated announces a reply (or an event post) in a discussion.
	EventPostCreated = "post.created"
	// EventPostUpdated announces an edit or a hide.
	EventPostUpdated = "post.updated"
	// EventPostDeleted announces a removed post.
	EventPostDeleted = "post.deleted"
	// EventDiscussionCreated announces a new discussion.
	EventDiscussionCreated = "discussion.created"
	// EventDiscussionUpdated announces a renamed, locked, stuck, tagged or
	// otherwise changed discussion.
	EventDiscussionUpdated = "discussion.updated"
	// EventDiscussionDeleted announces a removed discussion.
	EventDiscussionDeleted = "discussion.deleted"
	// EventPostLiked announces a like on a post.
	EventPostLiked = "post.liked"
	// EventPostUnliked announces that a like was withdrawn.
	EventPostUnliked = "post.unliked"
	// EventNotificationCreated announces a new inbox notification.
	EventNotificationCreated = "notification.created"
)

// realtimeEvent is the wire envelope of every pushed message.
type realtimeEvent struct {
	// Type is one of the Event* constants.
	Type string `json:"type"`
	// Data is the event's payload.
	Data any `json:"data"`
}

// realtimeHub owns the forum's realtime node.
//
// It is the single Centrifuge node of the process: created by the module on
// `OnServe`, started in a goroutine, and shut down on teardown. There is no
// standalone Centrifugo service and no Redis — the node uses Centrifuge's
// in-memory engine, which is what makes one binary enough.
type realtimeHub struct {
	// app is the PocketBase app.
	app core.App
	// logger records the node's activity.
	logger *slog.Logger
	// basePath is the module's mount path.
	basePath string
	// repo resolves discussions and accounts for the permission checks.
	repo *repository.Repository
	// permissions answers the forum's own access questions.
	permissions *domain.PermissionService
	// sessions resolves the caller of a handshake.
	sessions *session.Resolver
	// node is the Centrifuge node.
	node *centrifuge.Node
	// ws serves the WebSocket handshake.
	ws *centrifuge.WebsocketHandler
	// stopOnce makes the shutdown idempotent: the module binds it to both
	// teardown hooks, and a test triggers one of them.
	stopOnce sync.Once
}

// newRealtimeHub builds the node without starting it.
//
// The node's handlers are bound here and nowhere else:
//
//   - `OnConnecting` returns an empty reply. The CREDENTIALS come from the
//     HTTP layer (ServeHTTP injects them into the request context), which is
//     Centrifuge's documented way to authenticate a connection a browser
//     opens without custom headers.
//   - `OnConnect` gives each connection its OWN subscribe handler, bound to
//     the account resolved at handshake time. That is the only place the
//     subscribing user is knowable: `SubscribeEvent` carries the channel, not
//     the identity, so a node-wide handler could not answer "may THIS reader
//     see this discussion".
func newRealtimeHub(
	app core.App,
	basePath string,
	repo *repository.Repository,
	permissions *domain.PermissionService,
	sessions *session.Resolver,
	logger *slog.Logger,
) (*realtimeHub, error) {
	if app == nil {
		return nil, errors.New("realtime: nil app")
	}

	hub := &realtimeHub{
		app:         app,
		logger:      logger,
		basePath:    basePath,
		repo:        repo,
		permissions: permissions,
		sessions:    sessions,
	}

	node, err := centrifuge.New(centrifuge.Config{
		// The version is what the client sees in the connect reply, which is
		// what makes a protocol mismatch diagnosable.
		Version:  CoreVersion,
		Name:     "riff-forum",
		LogLevel: centrifuge.LogLevelError,
		LogHandler: func(entry centrifuge.LogEntry) {
			logger.Warn("realtime: "+entry.Message, slog.Any("fields", entry.Fields))
		},
	})
	if err != nil {
		return nil, errors.Wrap(err, "realtime: could not create the node")
	}

	node.OnConnecting(func(ctx context.Context, _ centrifuge.ConnectEvent) (centrifuge.ConnectReply, error) {
		// The credentials are already in the context; returning them here
		// would duplicate the resolution and could disagree with it.
		return centrifuge.ConnectReply{Context: ctx}, nil
	})

	node.OnConnect(func(client *centrifuge.Client) {
		client.OnSubscribe(hub.subscribeHandler(client.UserID()))

		client.OnDisconnect(func(event centrifuge.DisconnectEvent) {
			hub.logger.Debug("realtime: a client disconnected",
				slog.String("user", client.UserID()),
				slog.Int("code", int(event.Code)),
			)
		})
	})

	hub.node = node
	hub.ws = centrifuge.NewWebsocketHandler(node, centrifuge.WebsocketConfig{
		// Raw WebSocket without permessage-deflate: the payloads are small
		// JSON objects, and compression costs more than it saves at this size.
		Compression: false,
	})

	return hub, nil
}

// start runs the node and registers the publication hooks.
func (h *realtimeHub) start() {
	h.registerHooks()

	// `Run` blocks until `Shutdown`; the goroutine is the process's only
	// Centrifuge runtime.
	go func() {
		if err := h.node.Run(); err != nil {
			h.logger.Error("realtime: the node stopped", slog.String("error", err.Error()))
		}
	}()

	h.logger.Info("realtime: the node started", slog.String("path", h.basePath+realtimePath))
}

// stop shuts the node down.
//
// The shutdown drains the connections so a client sees a clean close (and its
// own reconnect logic, not a timeout). It is called from the module's
// termination hook, which is bound to both `OnTerminate` and
// `OnBootstrapClear` — a test triggers only the latter, so the second call is
// a no-op rather than a second shutdown.
func (h *realtimeHub) stop() {
	h.stopOnce.Do(func() {
		ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()

		if err := h.node.Shutdown(ctx); err != nil {
			h.logger.Warn("realtime: the node did not shut down cleanly", slog.String("error", err.Error()))
		}
	})
}

// ServeHTTP performs the WebSocket handshake.
//
// It resolves the same three credentials every other forum surface accepts
// (the `e.Auth` a middleware set, a bearer token or PAT, and the session
// cookie) and hands the identity to Centrifuge through the request context.
// An anonymous caller is a valid connection: a guest may read the forum, so a
// guest may subscribe to the public channels — the subscribe check is what
// keeps them out of the private ones.
func (h *realtimeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	record := h.sessions.ResolveRequest(r, nil)

	userID := ""
	info := []byte(`{}`)
	if record != nil {
		userID = record.Id
		info = realtimeClientInfo(h.basePath, record)
	}

	ctx := centrifuge.SetCredentials(r.Context(), &centrifuge.Credentials{
		UserID: userID,
		Info:   info,
	})

	h.ws.ServeHTTP(w, r.WithContext(ctx))
}

// handler is the PocketBase route's handler.
func (h *realtimeHub) handler(e *core.RequestEvent) error {
	h.ServeHTTP(e.Response, e.Request)
	return nil
}

// publish sends one event to a channel.
//
// Every publication is kept in a 25-entry, one-minute history stream: a client
// that loses its connection for a moment resubscribes with the position it
// reached and Centrifuge replays what it missed.
//
// A gap LONGER than that window is not replayed, and the node answers the
// resubscribe with `unrecoverable position` rather than silently pretending the
// client is up to date. The pages are written to tolerate a missed event — every
// handler revalidates instead of patching state, so the page heals on its next
// event or navigation — but the browser client does not yet turn that refusal
// into a revalidation of its own (see realtime.md, "Known gaps").
func (h *realtimeHub) publish(channel, eventType string, data any) {
	payload, err := json.Marshal(realtimeEvent{Type: eventType, Data: data})
	if err != nil {
		h.logger.Warn("realtime: could not marshal the event",
			slog.String("type", eventType),
			slog.String("error", err.Error()),
		)
		return
	}

	if _, err := h.node.Publish(channel, payload, centrifuge.WithHistory(25, time.Minute)); err != nil {
		h.logger.Warn("realtime: could not publish the event",
			slog.String("channel", channel),
			slog.String("type", eventType),
			slog.String("error", err.Error()),
		)
	}
}

// DisconnectUser closes every connection of one account.
//
// The forum calls it on logout: a session cookie that expires (or is cleared)
// must end the live stream too, or a signed-out browser keeps receiving the
// private events of the account it no longer controls.
func (h *realtimeHub) DisconnectUser(userID string) {
	if userID == "" {
		return
	}
	if err := h.node.Disconnect(userID); err != nil {
		h.logger.Debug("realtime: could not disconnect the account's connections",
			slog.String("user", userID),
			slog.String("error", err.Error()),
		)
	}
}

// realtimeClientInfo builds the presence blob for one account.
//
// It is what a join/leave push carries, so a reader can see WHO is viewing a
// discussion without a second request. Only public fields: the username and
// the avatar route. The avatar is a path, not an absolute URL — the client
// prefixes the mount path it already knows.
func realtimeClientInfo(basePath string, record *core.Record) []byte {
	info, err := json.Marshal(map[string]any{
		"id":       record.Id,
		"username": record.GetString("username"),
		"avatar":   strings.TrimSuffix(basePath, "/") + "/avatars/" + record.Id,
	})
	if err != nil {
		return []byte(`{}`)
	}
	return info
}
