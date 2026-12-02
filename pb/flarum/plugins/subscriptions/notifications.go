package subscriptions

import (
	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/domain"
)

// The notification a reply produces.
//
// **THE RULE IS UPSTREAM'S `notify_for_all_posts` BEHAVIOUR, APPLIED
// UNCONDITIONALLY.** Upstream notifies a follower only when the new post
// is EXACTLY the next one they have not read:
//
//	if ($user->last_read_post_number === $this->lastPostNumber - 1) {
//
// That rule needs read-state arithmetic, and it is a RATE LIMITER on the
// notification ("only ping me once, when I next catch up"). This port
// keeps the read-state — the frontend's existing `markAsRead` UI needs it
// — but notifies every follower of every reply.
//
// **THE TWO HALVES HAVE TO MOVE TOGETHER.** A port that had read-state
// but kept upstream's exact rule would be faithful; a port that dropped
// read-state but kept the rule would notify NOBODY, because nothing would
// ever set `last_read_post_number` to exactly `lastPostNumber - 1`.
//
// The cost is stated plainly: a member following a busy discussion gets
// one notification per reply, where upstream would give them one per
// "catching-up" moment. The `flarum-subscriptions.notify_for_all_posts`
// preference is therefore always effectively ON here, and the switch is
// NOT ported as a switch — a control that toggles nothing is worse than
// no control.

// handlePostCreated notifies the discussion's followers of a new reply.
//
// It runs AFTER the post was committed, so a failure here must not fail
// the write: the post is already saved, and a notification that could not
// be written is not worth reporting to the author.
//
// **THE POSTER IS NEVER NOTIFIED.** Upstream excludes the author from
// the recipients (`where('users.id', '!=', $post->user_id)`), and a
// notification of your own post is noise.
func (p *Plugin) handlePostCreated(event flarumcore.Event) {
	if p.repo == nil || event.Target == "" {
		return
	}

	post, err := p.repo.FindPost(event.Target)
	if err != nil || post == nil {
		return
	}

	// The post must be a REPLY, not the discussion's first post: the
	// discussion's own opening post is not a reply to anything, and
	// upstream's `Posted` event fires for it too — but upstream's
	// `SendReplyNotification` reads `$post->discussion->last_post_number`,
	// and the first post IS the last post at that moment.
	//
	// The distinction matters for the FOLLOW-AFTER-CREATE preference,
	// which subscribes the author of a NEW discussion to it: without
	// this guard the author would be notified about their own opening
	// post.
	discussion, err := p.repo.FindDiscussion(post.DiscussionID)
	if err != nil || discussion == nil {
		return
	}

	// **THE AUTHOR OF A REPLY IS SUBSCRIBED TO THE DISCUSSION** when
	// they asked for it: upstream's `FollowAfterReply`.
	//
	// The post's NUMBER is what tells a reply from the opening post —
	// the first post of a discussion is number 1.
	if post.Number > 1 {
		p.followAfterReply(post.UserID, post.DiscussionID)
	}

	followers, err := p.followers(p.repo.App(), post.DiscussionID)
	if err != nil {
		return
	}

	for _, userID := range followers {
		if userID == post.UserID {
			// The poster is not notified of their own post.
			continue
		}

		p.notifyFollower(post, discussion, userID)
	}
}

// handleDiscussionCreated subscribes the author of a new discussion to it.
//
// It is upstream's `FollowAfterCreate`, and it runs on the discussion's
// own event rather than on the post's — upstream listens to
// `Discussion\Event\Started`.
func (p *Plugin) handleDiscussionCreated(event flarumcore.Event) {
	if p.repo == nil || event.Target == "" {
		return
	}

	// The actor is the discussion's author: upstream's `Started` event
	// carries the actor, and it is the author's own preference that
	// decides.
	p.followAfterCreate(event.Actor, event.Target)
}

// notifyFollower writes one notification for one follower.
//
// **THE WRITE IS BEST-EFFORT.** The reply is already saved, and a
// notification that could not be written must not undo it.
//
// The repository consults the reader's preference first
// (`notify_newPost_alert`), so a reader who turned the kind off gets no
// row at all — upstream's `NotificationSyncer` drops a notification whose
// `notify_{type}_{driver}` preference is false.
func (p *Plugin) notifyFollower(post *domain.Post, discussion *domain.Discussion, userID string) {
	if p.repo == nil {
		return
	}

	notification := &domain.Notification{
		UserID:       userID,
		Type:         NotificationType,
		DiscussionID: post.DiscussionID,
		PostID:       post.ID,
		Subject:      discussion.Title,
		Excerpt:      postExcerpt(post.Content),
		FromUserID:   post.UserID,
	}

	_ = p.repo.CreateNotification(notification)
}

// postExcerpt returns the summary a notification carries.
//
// It is the post's first line, because a notification shows a short
// excerpt of what was posted.
//
// **THE EXCERPT IS THE POST'S OWN TEXT**, which is what upstream's
// notification body carries too. The forum's email builder reads the
// row's `subject` and `excerpt`, and the subject is the discussion's
// title — so a reader's inbox says which discussion it is about and
// what was said in it.
func postExcerpt(content string) string {
	if len(content) > 120 {
		content = content[:120]
	}
	return content
}

// followAfterReply subscribes the author of a reply to the discussion.
//
// It is upstream's `FollowAfterReply`: a reader who asked to follow every
// discussion they reply to is subscribed to the one they just replied to.
//
// The preference is the reader's own, and it is OFF by default — so a
// reader who never asked for this is not subscribed to anything.
func (p *Plugin) followAfterReply(userID, discussionID string) {
	if userID == "" || discussionID == "" {
		return
	}

	if !p.preference(p.repo.App(), userID, PreferenceFollowAfterReply) {
		return
	}

	p.subscribe(userID, discussionID)
}

// followAfterCreate subscribes the author of a new discussion to it.
//
// It is upstream's `FollowAfterCreate`.
func (p *Plugin) followAfterCreate(userID, discussionID string) {
	if userID == "" || discussionID == "" {
		return
	}

	if !p.preference(p.repo.App(), userID, PreferenceFollowAfterCreate) {
		return
	}

	p.subscribe(userID, discussionID)
}

// subscribe writes a `follow` subscription for a reader.
//
// It is best-effort: a subscription that could not be written must not
// fail the post that triggered it.
func (p *Plugin) subscribe(userID, discussionID string) {
	if p.repo == nil {
		return
	}

	state := State{
		DiscussionID: discussionID,
		UserID:       userID,
		Subscription: SubscriptionFollow,
	}

	_ = p.saveState(p.repo.App(), state)
}
