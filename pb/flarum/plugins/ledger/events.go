package ledger

import (
	"context"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	flarumcore "github.com/incurl/riff/pb/flarum/core"
)

// The event wiring.
//
// The plugin subscribes to the forum's own event bus and settles each event
// through the rule layer. Three properties matter:
//
//   - **Every settlement is IDEMPOTENT.** The key is derived from the event
//     and its target, so an event dispatched twice — a retry, a double
//     click, a plugin that dispatches again — settles once.
//   - **A settlement failure never fails the forum action.** A post that was
//     written stays written even if its points could not be issued; the
//     failure is logged, not propagated. Points are an incentive, and an
//     incentive must not be able to stop somebody posting.
//   - **Nothing is settled for a member the rule excludes**, which the rule
//     layer decides — the event path does not second-guess it.

// settleEvent is the shared path for every bus event.
//
// The event id is `name:target`, so two DIFFERENT events of the same kind
// (two posts) settle separately while the SAME event settles once.
func (p *Plugin) settleEvent(ctx context.Context, app core.App, actionType, actorID, targetID string) {
	if actorID == "" {
		// A system action with no actor earns nobody anything. A reward
		// needs a member to reward.
		return
	}

	groups := p.groupIDsOf(app, actorID)

	decision, result, err := p.engine.Settle(ctx, app, actionType, actorID,
		actionType+":"+targetID, targetID, groups, p.now())
	if err != nil {
		p.logger.Error("ledger: an event settlement failed",
			"action", actionType, "actor", actorID, "target", targetID, "error", err.Error())
		return
	}

	if !decision.Allowed {
		// A refusal is an ordinary outcome (a cap reached, a cooldown, a
		// disabled rule), so it is NOT an error. It is logged at the
		// verbose level rather than warned about, because a busy forum
		// reaches its daily caps constantly.
		p.logger.Info("ledger: an event did not settle",
			"action", actionType, "actor", actorID, "reason", decision.Reason)
		return
	}

	if result.Duplicate {
		// The idempotency key had already settled. This is the mechanism
		// working, not a problem.
		return
	}

	p.logger.Info("ledger: an event settled",
		"action", actionType, "actor", actorID,
		"amount", decision.Amount, "transaction", result.TransactionID)
}

// groupIDsOf returns the forum groups an account belongs to.
//
// A failure reads as "no groups", which is the conservative answer for the
// rule layer's EXCLUSION check only in the sense that it lets the rule
// apply — so the failure is logged rather than swallowed, because an
// exclusion that silently stops applying is a rule the operator believes is
// enforced and is not.
func (p *Plugin) groupIDsOf(app core.App, userID string) []string {
	if p.groupLookup == nil {
		return nil
	}

	groups, err := p.groupLookup(app, userID)
	if err != nil {
		p.logger.Warn("ledger: an account's groups could not be read, so rule exclusions may not apply",
			"user", userID, "error", err.Error())
		return nil
	}

	return groups
}

// subscribe wires the plugin to the forum's event bus.
//
// The events are the forum's OWN, dispatched by the core and by the likes
// plugin — the plugin does not hook the repository or the handlers, so a
// settlement cannot be skipped by a code path that forgets to call it, and
// it cannot be triggered twice by one that calls it twice.
//
// The handlers run SYNCHRONOUSLY on the bus. A settlement is one indexed
// read plus one insert plus two cache updates, which is cheaper than the
// request that caused it; detaching it into a goroutine would add a
// scheduling hop, a shutdown race and a lost settlement on teardown — all
// to save time the request does not notice.
func (p *Plugin) subscribe(bus *flarumcore.EventBus) {
	if bus == nil {
		return
	}

	// A new account earns the registration reward.
	bus.SubscribeAfter(flarumcore.EventUserRegistered, PluginID, 0,
		func(ctx context.Context, event flarumcore.Event) {
			p.settleEvent(ctx, p.app, ActionRegister, event.Actor, event.Target)
		})

	// Starting a discussion and writing a reply are the two participation
	// rewards, and they are DIFFERENT actions: a discussion's first post is
	// one event, and a reply is another.
	bus.SubscribeAfter(flarumcore.EventDiscussionCreated, PluginID, 0,
		func(ctx context.Context, event flarumcore.Event) {
			p.settleEvent(ctx, p.app, ActionCreateDiscussion, event.Actor, event.Target)
		})
	bus.SubscribeAfter(flarumcore.EventPostCreated, PluginID, 0,
		func(ctx context.Context, event flarumcore.Event) {
			// The event post a RENAME writes is not a reply and must not
			// earn the reply reward: the forum stores a rename as a post of
			// type `discussionRenamed`, and treating it as a comment would
			// pay a member for renaming their own discussion.
			if p.isEventPost(event.Target) {
				return
			}
			p.settleEvent(ctx, p.app, ActionCreatePost, event.Actor, event.Target)
		})

	// A like rewards the post's AUTHOR, not the liker. A member cannot
	// farm points by liking their own posts, because the actor is never the
	// one rewarded.
	bus.SubscribeAfter(flarumcore.EventPostLiked, PluginID, 0,
		func(ctx context.Context, event flarumcore.Event) {
			author := p.postAuthor(event.Target)
			if author == "" || author == event.Actor {
				// A like on one's own post rewards nobody, which is what
				// stops the simplest farm of all.
				return
			}
			// The event id carries the LIKER, so the same post liked by two
			// different members settles twice while one like settles once.
			p.settleEvent(ctx, p.app, ActionPostLiked, author, event.Target+":"+event.Actor)
		})

	// A deleted post deducts from its author.
	bus.SubscribeAfter(flarumcore.EventPostDeleted, PluginID, 0,
		func(ctx context.Context, event flarumcore.Event) {
			author := p.postAuthor(event.Target)
			if author == "" {
				return
			}
			p.settleEvent(ctx, p.app, ActionPostDeleted, author, event.Target)
		})
}

// isEventPost reports whether a post is an EVENT post rather than a comment.
//
// The forum stores a discussion rename and a retag as posts so the stream
// can render them. They take a post NUMBER but they are not replies, and
// paying a member for one would let them earn by editing their own title.
func (p *Plugin) isEventPost(postID string) bool {
	if postID == "" {
		return false
	}

	collection, err := p.app.FindCollectionByNameOrId(p.postsPhysical)
	if err != nil {
		return false
	}

	record, err := p.app.FindRecordById(collection, postID)
	if err != nil {
		return false
	}

	return record.GetString("type") != "comment"
}

// postAuthor returns the account that wrote a post, or "".
func (p *Plugin) postAuthor(postID string) string {
	if postID == "" {
		return ""
	}

	collection, err := p.app.FindCollectionByNameOrId(p.postsPhysical)
	if err != nil {
		return ""
	}

	record, err := p.app.FindRecordById(collection, postID)
	if err != nil {
		return ""
	}

	return record.GetString("user")
}

// awardFeatured settles the featured or pinned reward for a post's author.
//
// It is an EXPLICIT administrative action rather than a bus event, because
// the forum's core dispatches no "this post was featured" event: pinning is
// the sticky plugin's column and featuring is an operator's decision. The
// administrator's call is the event, and the idempotency key carries the
// post and the kind so the same post cannot be awarded twice for the same
// reason.
func (p *Plugin) awardFeatured(ctx context.Context, app core.App, actionType, postID string) (SettlementDecision, PostResult, error) {
	author := p.postAuthor(postID)
	if author == "" {
		return SettlementDecision{}, PostResult{}, errNoAuthor
	}

	return p.engine.Settle(ctx, app, actionType, author,
		actionType+":"+postID, postID, p.groupIDsOf(app, author), p.now())
}

// errNoAuthor reports a post whose author could not be resolved.
var errNoAuthor = errors.New("ledger: the post's author could not be resolved")
