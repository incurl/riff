package flarum

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/domain"
)

// registerHooks binds the publication hooks.
//
// Every write that changes what a reader is looking at is announced HERE, at
// the collection level, rather than from the handlers that perform it. That is
// deliberate: a post is created by the core's reply handler, by the import
// path, by a plugin and by a test's direct `app.Save`, and a publish call in
// each of those sites would eventually miss one — which is exactly how a
// forum ends up with a live feed that works for replies but not for edits.
//
// The hooks are AFTER-SUCCESS hooks, so a write that fails validation never
// announces anything. They publish synchronously: the record event is shared
// with the framework and must not be read from another goroutine (see
// AGENTS.md's detached-worker note), and publishing is a memory-broker write,
// not a network call.
func (h *realtimeHub) registerHooks() {
	h.app.OnRecordAfterCreateSuccess("forum_posts").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishPost(EventPostCreated, e.Record)
		return nil
	})

	h.app.OnRecordAfterUpdateSuccess("forum_posts").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishPost(EventPostUpdated, e.Record)
		return nil
	})

	h.app.OnRecordAfterDeleteSuccess("forum_posts").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishPost(EventPostDeleted, e.Record)
		return nil
	})

	h.app.OnRecordAfterCreateSuccess("forum_discussions").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishDiscussion(EventDiscussionCreated, e.Record)
		return nil
	})

	h.app.OnRecordAfterUpdateSuccess("forum_discussions").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishDiscussion(EventDiscussionUpdated, e.Record)
		return nil
	})

	h.app.OnRecordAfterDeleteSuccess("forum_discussions").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishDiscussion(EventDiscussionDeleted, e.Record)
		return nil
	})

	// A like is its own event, not a post update: the post row does not
	// change, and the reader who is notified is the POST'S AUTHOR, whose
	// personal channel is what the second publish reaches.
	h.app.OnRecordAfterCreateSuccess("forum_likes").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishLike(EventPostLiked, e.Record)
		return nil
	})

	h.app.OnRecordAfterDeleteSuccess("forum_likes").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		h.publishLike(EventPostUnliked, e.Record)
		return nil
	})

	// The inbox is the host's collection, shared with the memos side; a new
	// row is what makes the forum's notification badge live.
	//
	// The payload is the notification's JSON:API RESOURCE DOCUMENT, not a
	// summary of it.
	//
	// Upstream's `flarum/realtime` publishes the resource itself and the
	// client answers with `app.store.pushPayload(data)`: the notification
	// lands in the store, so the inbox renders it without a refetch. The
	// payload is built by the API's own `Generator`, which fetches the
	// resource with the RECIPIENT as the actor — so the notification is
	// serialized exactly as that reader would have fetched it.
	//
	// This port published `{id, kind, user}` instead, which the client
	// cannot consume: `pushPayload` wants a document with `data` (and
	// `included` for the records its relationships point at), so the only
	// thing the client could do with it was bump the badge counter. The
	// inbox therefore stayed stale until the reader reloaded the page.
	//
	// The PHYSICAL collection name, like every other hook in this file
	// (`forum_posts`, `forum_discussions`, `forum_likes`).
	//
	// The hook said `"notifications"` — the LOGICAL name — and that is the
	// HOST's collection (the memos side's inbox, whose `type` field allows
	// only SPACE_INVITATION, MEMO_COMMENT and MEMO_MENTION). The forum's
	// inbox is `forum_notifications`, which is what the repository writes
	// to and what carries the forum's kinds (postLiked, commentOnPost,
	// userMentioned, …).
	//
	// So the hook was bound to a collection the forum never writes to, and
	// the notification push NEVER FIRED: a reader's inbox badge stayed
	// frozen until the page was reloaded. The name is the whole bug — a
	// hook bound to a collection nobody writes is a hook that never runs.
	h.app.OnRecordAfterCreateSuccess("forum_notifications").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		userID := e.Record.GetString("user")
		if userID == "" {
			return nil
		}

		payload := h.notificationPayload(e.Record)
		if payload == nil {
			// The notification could not be serialized. The badge is
			// still worth having, so the summary is published instead —
			// a badge without an inbox row beats no badge at all.
			h.publish(ChannelUser(userID), EventNotificationCreated, map[string]any{
				"id":   e.Record.Id,
				"kind": e.Record.GetString("type"),
				"user": userID,
			})
			return nil
		}

		h.publish(ChannelUser(userID), EventNotificationCreated, payload)
		return nil
	})
}

// notificationPayload builds the JSON:API document a notification is
// published as.
//
// The document is the resource plus the records its relationships point at
// — the `fromUser` above all, because the frontend resolves a relation
// through the STORE (`Model.hasOne` is `store.getById(type, id)`), so a
// relationship whose target never arrived reads as ABSENT. A notification
// whose author is missing renders a blank row.
//
// The serialization is the RECIPIENT's: the notification belongs to that
// account, so the fields it may see are the ones it would see by fetching
// it. The upstream generator makes the same request with the recipient as
// the actor.
func (h *realtimeHub) notificationPayload(record *core.Record) map[string]any {
	notification := h.repo.NotificationFromRecord(record)
	if notification == nil {
		return nil
	}

	// The `fromUser` is the account that caused the notification, and it is
	// what the inbox row shows. Without it the row is blank.
	users := make([]*domain.User, 0, 2)
	for _, id := range []string{notification.FromUserID, notification.UserID} {
		if id == "" {
			continue
		}
		user, err := h.repo.UserByID(id)
		if err != nil || user == nil {
			continue
		}
		users = append(users, user)
	}

	return api.NotificationDocument(notification, users)
}

// publishPost announces a post's change.
//
// It goes to the discussion's channel AND to the forum channel: the discussion
// page needs the former, and the index page's ordering (`lastPostedAt`)
// changes with the latter. A client that is on both de-duplicates by post id,
// which is why the id is in the payload.
func (h *realtimeHub) publishPost(eventType string, post *core.Record) {
	discussionID := post.GetString("discussion")
	if discussionID == "" {
		return
	}

	data := map[string]any{
		"discussionId": discussionID,
		"postId":       post.Id,
		"number":       post.GetInt("number"),
		"userId":       post.GetString("user"),
		"postType":     post.GetString("type"),
	}

	h.publish(ChannelDiscussion(discussionID), eventType, data)
	h.publish(ChannelForum, eventType, data)
}

// publishDiscussion announces a discussion's change.
func (h *realtimeHub) publishDiscussion(eventType string, discussion *core.Record) {
	data := map[string]any{
		"discussionId": discussion.Id,
		"title":        discussion.GetString("title"),
		"slug":         discussion.GetString("slug"),
		"userId":       discussion.GetString("user"),
		"state":        discussion.GetString("state"),
	}

	h.publish(ChannelForum, eventType, data)
	h.publish(ChannelDiscussion(discussion.Id), eventType, data)
}

// publishLike announces a like.
//
// The event reaches the discussion (so every reader's tally stays correct) and
// the post's author's personal channel (so the notification badge and the
// "somebody liked your post" flow can react). The liker is included so a
// reader can ignore their own action.
func (h *realtimeHub) publishLike(eventType string, like *core.Record) {
	postID := like.GetString("post")
	if postID == "" {
		return
	}

	post, err := h.app.FindRecordById("forum_posts", postID)
	if err != nil {
		// The post is gone; the discussion channel will hear about the
		// delete through its own hook, so there is nothing to announce.
		return
	}

	data := map[string]any{
		"postId":       postID,
		"discussionId": post.GetString("discussion"),
		"userId":       like.GetString("user"),
		"postAuthorId": post.GetString("user"),
	}

	if discussionID := post.GetString("discussion"); discussionID != "" {
		h.publish(ChannelDiscussion(discussionID), eventType, data)
	}
	if authorID := post.GetString("user"); authorID != "" {
		h.publish(ChannelUser(authorID), eventType, data)
	}
}
