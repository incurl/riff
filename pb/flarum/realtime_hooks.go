package flarum

import (
	"github.com/pocketbase/pocketbase/core"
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
	h.app.OnRecordAfterCreateSuccess("notifications").BindFunc(func(e *core.RecordEvent) error {
		defer func() { _ = e.Next() }()
		userID := e.Record.GetString("user")
		if userID == "" {
			return nil
		}
		h.publish(ChannelUser(userID), EventNotificationCreated, map[string]any{
			"id":   e.Record.Id,
			"kind": e.Record.GetString("type"),
			"user": userID,
		})
		return nil
	})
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
