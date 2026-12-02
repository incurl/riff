package subscriptions

import (
	"context"
	"strconv"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/plugin"
)

// The READ side of the two attributes, and the WRITE side of both.
//
// **THE READS ARE BATCHED PER PAGE.** An attribute is computed for EVERY
// discussion on a page, and the frontend draws a subscription badge on
// every one of them. A per-discussion read is one query per row — a page
// of twenty discussions is twenty queries, on top of the listing's own.
//
// The batch is keyed on the READER, because the state is the reader's
// own: the same discussion has a different subscription for a different
// reader, and a key without the reader would serve one reader's answer to
// another.
//
// The batch lives in the REQUEST cache (`plugin.RequestCache`), which is
// per request by construction. The plugin does NOT know the page's ids
// when the first row's attribute is computed, so it cannot prime its own
// batch — the cache memoizes per (reader, discussion) pair, and the whole
// page's states are read in ONE query by [Plugin.statesFor].

// stateCacheKey names one reader's state for one discussion.
//
// The reader is part of the key: the state is the reader's own.
func stateCacheKey(userID, discussionID string) string {
	return "subscriptions.state:" + userID + ":" + discussionID
}

// stateFor returns the reader's state for one discussion.
//
// **THE PAGE'S STATES ARE READ IN ONE QUERY** (see [Plugin.statesForPage]),
// and the result is memoized for the request. A discussion outside the
// page's batch falls through to a direct read.
//
// An absent row is NOT an error: it is a reader with no subscription and
// nothing read, which is every reader's state before they touch anything.
func (p *Plugin) stateFor(ctx context.Context, app core.App, discussionID, userID string) (State, error) {
	if discussionID == "" || userID == "" {
		return State{}, nil
	}

	value, err := plugin.RequestCacheFrom(ctx).Get(
		stateCacheKey(userID, discussionID),
		func() (any, error) {
			return p.stateFromPage(ctx, app, discussionID, userID)
		},
	)
	if err != nil {
		return State{}, err
	}

	state, ok := value.(State)
	if !ok {
		// A cache that held something else is a bug, not a state to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return p.stateFromPage(ctx, app, discussionID, userID)
	}

	return state, nil
}

// subscriptionFor returns the reader's subscription for a discussion.
//
// It answers `null` for a reader with no subscription — upstream's
// nullable attribute, and what the frontend branches on
// (`discussion.subscription() || 'none'`).
//
// **AN ANONYMOUS READER HAS NO SUBSCRIPTION.** The state is the reader's
// own, and an anonymous reader has no account to own one.
func (p *Plugin) subscriptionFor(ctx context.Context, actorID, discussionID string) (any, error) {
	state, err := p.stateFor(ctx, p.app(), discussionID, actorID)
	if err != nil {
		return nil, err
	}

	if state.Subscription == "" {
		return nil, nil
	}
	return state.Subscription, nil
}

// lastReadPostNumberFor returns the last post the reader has read.
//
// It answers `null` for a reader who has read nothing: upstream's
// attribute is nullable too, and the frontend's arithmetic
// (`lastPostNumber() - (lastReadPostNumber() || 0)`) treats a missing
// value as zero.
func (p *Plugin) lastReadPostNumberFor(ctx context.Context, actorID, discussionID string) (any, error) {
	state, err := p.stateFor(ctx, p.app(), discussionID, actorID)
	if err != nil {
		return nil, err
	}

	if state.LastReadPostNumber == 0 {
		return nil, nil
	}
	return state.LastReadPostNumber, nil
}

// writeSubscription applies the subscription the client sent.
//
// **THE SUBSCRIPTION IS THE CALLER'S OWN.** Upstream's setter takes
// `$context->getActor()` and writes `$discussion->stateFor($actor)`, so
// one reader can never change another's.
//
// **AN UNRECOGNISED VALUE CLEARS THE SUBSCRIPTION**, which is upstream's
// rule: `if (! in_array($subscription, ['follow', 'ignore']))` falls back
// to null. A client that sends `'bogus'` ends up with no subscription —
// not an error, and not a stored garbage value.
//
// **A MISSING SUBSCRIPTION IS NOT A CLEARED ONE.** The core only calls the
// writer for an attribute the request actually carried, so a PATCH with no
// attributes leaves the reader's subscription alone — upstream's own test
// `updating_a_discussion_without_attributes_leaves_the_subscription_alone`
// pins that.
func (p *Plugin) writeSubscription(ctx context.Context, req *plugin.AttributeWriteRequest) error {
	if req.ActorID == "" || req.RecordID == "" {
		return nil
	}

	// **THE VALUE IS THE CLIENT'S JSON.** It is a string when the client
	// sent one, and anything else means the client sent something the
	// server does not recognise — which upstream's rule CLEARS the
	// subscription for.
	subscription, isString := req.Value.(string)
	if !isString {
		subscription = ""
	}
	if subscription != SubscriptionFollow && subscription != SubscriptionIgnore {
		subscription = ""
	}

	state, err := p.stateFor(ctx, req.App, req.RecordID, req.ActorID)
	if err != nil {
		return err
	}

	state.Subscription = subscription
	state.DiscussionID = req.RecordID
	state.UserID = req.ActorID

	return p.saveState(req.App, state)
}

// writeLastReadPostNumber applies the read position the client sent.
//
// It is upstream's `lastReadPostNumber` attribute, and the frontend
// already sends it: the "mark as read" swipe on a discussion list item
// and the end of the thread on the discussion page both save it. The
// server used to DROP it, so the frontend's read-state UI never worked.
//
// **THE READ POSITION IS NEVER NEGATIVE.** A client that sends a
// negative number is asking for a position before the first post, and
// storing it would make the frontend's arithmetic produce a count
// larger than the discussion has.
//
// **THE READ POSITION NEVER MOVES BACKWARDS.** Upstream's bulk
// read-state endpoint only ever moves it forward, and a reader who
// scrolls back up does not un-read what they have already read. A
// client that sends a SMALLER number keeps the larger one.
func (p *Plugin) writeLastReadPostNumber(ctx context.Context, req *plugin.AttributeWriteRequest) error {
	if req.ActorID == "" || req.RecordID == "" {
		return nil
	}

	number, ok := attributeNumber(req.Value)
	if !ok {
		return nil
	}
	if number < 0 {
		number = 0
	}

	state, err := p.stateFor(ctx, req.App, req.RecordID, req.ActorID)
	if err != nil {
		return err
	}

	if number > state.LastReadPostNumber {
		state.LastReadPostNumber = number
	}

	state.DiscussionID = req.RecordID
	state.UserID = req.ActorID

	return p.saveState(req.App, state)
}

// attributeNumber reads a number the client sent.
//
// The client sent JSON, so the number arrives as a `float64` — and a
// client that sent it as a string (a hand-written API call) sends a
// `string`. Both are accepted, because an attribute the server refuses
// to read is a control that changes nothing.
func attributeNumber(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case string:
		parsed, err := strconv.Atoi(typed)
		if err != nil {
			return 0, false
		}
		return parsed, true
	case nil:
		return 0, false
	default:
		return 0, false
	}
}

// app returns the PocketBase app the plugin writes through.
//
// It is the app the plugin was built with, and every write goes through
// it. A nil app means the plugin was never wired into a forum, and the
// calls that need it are no-ops rather than a nil dereference.
func (p *Plugin) app() core.App {
	if p.repo == nil {
		return nil
	}
	return p.repo.App()
}

// errNoRepository reports a plugin that was never wired into a forum.
var errNoRepository = errors.New("subscriptions: the plugin is not attached to a forum")
