package flarum

import (
	"context"
	"strings"
	"time"

	"github.com/centrifugal/centrifuge"

	"github.com/incurl/riff/pb/flarum/domain"
)

// subscribeHandler builds the subscribe handler for ONE connection.
//
// The actor is resolved once, at handshake time, and captured: every
// subscription a connection makes is asked about the same account, and
// re-reading the account for each channel would be one query per subscription
// for an answer that cannot change without a reconnect.
func (h *realtimeHub) subscribeHandler(userID string) centrifuge.SubscribeHandler {
	actor := h.domainActor(userID)

	return func(e centrifuge.SubscribeEvent, cb centrifuge.SubscribeCallback) {
		if !h.channelAllowed(actor, e.Channel) {
			// `ErrorPermissionDenied` makes the client's subscription fail
			// with a 403-shaped error rather than silently receiving nothing
			// — a silent no-op would look like a broken websocket.
			cb(centrifuge.SubscribeReply{}, centrifuge.ErrorPermissionDenied)
			return
		}

		cb(centrifuge.SubscribeReply{
			Options: centrifuge.SubscribeOptions{
				// Presence and join/leave are what make "3 people are reading
				// this" possible. EmitPresence registers this client in the
				// channel's presence set; EmitJoinLeave broadcasts its join
				// so the others hear about it.
				EmitPresence:  true,
				EmitJoinLeave: true,
				// The reader receives the join/leave messages only if it
				// asked for them, which is what `join_leave: true` in the
				// subscribe request means.
				PushJoinLeave: e.JoinLeave,
				// Recovery is what makes a reconnect resume instead of
				// reloading: the client sends the position it reached and
				// Centrifuge replays the publications after it.
				EnableRecovery:    e.Recoverable,
				EnablePositioning: e.Positioned || e.Recoverable,
			},
		}, nil)
	}
}

// channelAllowed reports whether an actor may subscribe to a channel.
//
// The namespaces are closed: anything that is not one of the four shapes is
// refused, so a client cannot invent a channel name and read another
// namespace by accident.
func (h *realtimeHub) channelAllowed(actor domain.Actor, channel string) bool {
	switch {
	case channel == ChannelForum, channel == ChannelAnnouncement:
		return h.can(actor, domain.PermissionViewForum)
	case strings.HasPrefix(channel, channelUserPrefix):
		id := strings.TrimPrefix(channel, channelUserPrefix)
		// A personal channel is the account's own: even a moderator may not
		// read somebody else's notifications.
		return id != "" && actor.UserID == id
	case strings.HasPrefix(channel, channelDiscussionPrefix):
		return h.canViewDiscussion(actor, strings.TrimPrefix(channel, channelDiscussionPrefix))
	default:
		return false
	}
}

// canViewDiscussion reports whether an actor may watch one discussion.
//
// It is the SAME question the discussion page's handler asks before serving
// the page: the forum must be visible, the discussion must exist, and a hidden
// discussion is only visible to a caller who may hide discussions. Without
// this check a hidden discussion's posts would stream to every reader — the
// page would refuse and the socket would leak.
func (h *realtimeHub) canViewDiscussion(actor domain.Actor, discussionID string) bool {
	if discussionID == "" || !h.can(actor, domain.PermissionViewForum) {
		return false
	}

	discussion, err := h.repo.FindDiscussion(discussionID)
	if err != nil || discussion == nil {
		return false
	}

	if discussion.IsHidden && !h.can(actor, domain.PermissionHideDiscussion) {
		return false
	}

	return true
}

// can asks the permission service one question about an actor.
func (h *realtimeHub) can(actor domain.Actor, action string) bool {
	allowed, err := h.permissions.Can(
		context.Background(),
		actor,
		action,
		"forums",
		"1",
	)
	if err != nil {
		h.logger.Warn("realtime: the permission check failed",
			"action", action,
			"error", err.Error(),
		)
		return false
	}
	return allowed
}

// domainActor projects one account onto the permission service's actor.
//
// It mirrors the API server's projection (including the suspension rule, where
// a suspended account is a guest), because the socket and the page must agree:
// a suspended reader may keep reading, and must not gain a permission the page
// would refuse.
func (h *realtimeHub) domainActor(userID string) domain.Actor {
	if userID == "" {
		return domain.Actor{}
	}

	user, err := h.repo.UserByID(userID)
	if err != nil || user == nil {
		return domain.Actor{}
	}

	if !user.IsAdmin && !user.SuspendedUntil.IsZero() && user.SuspendedUntil.After(time.Now()) {
		return domain.SuspendedActor(user.ID, user.IsAdmin)
	}

	groupIDs, err := h.repo.UserGroupIDs(user.ID)
	if err != nil {
		groupIDs = nil
	}

	return domain.ActorFor(user.ID, user.IsAdmin, groupIDs)
}
