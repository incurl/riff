// Package subscriptions is the forum's Subscriptions plugin.
//
// It mirrors upstream Flarum's `flarum/subscriptions` extension: a reader
// FOLLOWS a discussion to be told about its replies, or IGNORES it to keep
// it out of the way.
//
// # THE TWO FACTS THAT SHAPE EVERY DECISION
//
//  1. **riff's forum had NO read-state table.** Upstream's notification
//     rule depends on one, and the frontend's read-state UI depends on one
//     too. This port adds the table, so the frontend's existing
//     `lastReadPostNumber` save starts working — but the notification rule
//     is upstream's `notify_for_all_posts` behaviour applied
//     unconditionally: every follower is notified of every new reply.
//     The two halves have to move together: a port that had read-state but
//     kept upstream's exact next-unread rule would be faithful, and a port
//     that dropped read-state but kept the rule would notify nobody.
//     See `docs/handoff/subscriptions-extension.md` §2.3.
//
//  2. **Upstream's `subscription` is a WRITABLE ATTRIBUTE on the discussion
//     resource**, not a route. Upstream has NO route at all: the whole
//     write path is `PATCH /api/discussions/{id}` with
//     `data.attributes.subscription`, and the frontend calls it with
//     `discussion.save({ subscription: 'follow' })`. So this port needed a
//     NEW CORE SEAM — `plugin.AttributeWriter` — rather than a plugin
//     route, because a plugin route would diverge from upstream's wire
//     format and upstream's own tests exercise the PATCH.
//
// What is NOT ported is recorded in DECISIONS.md and in
// `docs/handoff/subscriptions-extension.md` §7: upstream's exact
// next-unread notification rule, the `notify_for_all_posts` switch (it is
// the only behaviour here, so a switch for it toggles nothing), the
// `markedAllAsReadAt` bulk read-state, the `flarum/deck` integration and
// the approval extension's hook.
package subscriptions

import (
	"context"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"
)

// PluginID is the plugin's id.
//
// It is upstream's extension id, so the documentation, the catalogue
// namespace and the preference keys line up with `flarum/subscriptions`.
//
// **THE DERIVED ID MUST MATCH THE COMPOSER NAME.** The frontend bundle
// assigns itself onto `flarum.extensions` under the id derived from the
// composer name (`flarum/subscriptions` → `flarum-subscriptions`), and
// that id is also the translation namespace and the notification
// preference prefix. A composer name of anything else leaves the
// extension's strings in a namespace nothing loads.
const PluginID = "flarum/subscriptions"

// Version is the plugin's version.
const Version = "1.0.0"

// The subscription values.
//
// These are upstream's own spellings, stored in the `subscription`
// column: `follow` and `ignore`, and the ABSENCE of a subscription is
// neither of them — it is an empty column, which is what upstream's
// nullable enum means.
//
// **AN UNRECOGNISED VALUE CLEARS THE SUBSCRIPTION.** Upstream's setter
// checks `if (! in_array($subscription, ['follow', 'ignore']))` and
// falls back to null, so a client that sends `'bogus'` ends up with no
// subscription rather than an error and rather than a stored garbage
// value.
const (
	// SubscriptionFollow means the reader is notified of the
	// discussion's replies.
	SubscriptionFollow = "follow"
	// SubscriptionIgnore means the reader is not notified, and the
	// discussion is hidden from the all-discussions page.
	SubscriptionIgnore = "ignore"
)

// NotificationType is the kind of notification a reply produces.
//
// It is upstream's `NewPostBlueprint::getType()` (`newPost`), and the
// frontend looks the notification component up by that name.
//
// The forum's notifications collection is the authority on what a
// notification may be: a `SelectField` refuses a value it does not
// allow, so a kind the collection does not carry cannot be written at
// all — and the notification is silently lost.
const NotificationType = "newPost"

// The preference keys the plugin reads.
//
// They are upstream's own spellings, and they are PER-USER PREFERENCES
// (upstream's `Extend\User()->registerPreference`), not admin settings.
// A reader's preference lives in the account's forum profile, and the
// frontend writes it through `user.savePreferences({…})`.
//
// The `flarum-subscriptions.notify_for_all_posts` preference is NOT
// read here: this port notifies every follower unconditionally, so a
// switch for it would be a control that changes nothing — the
// dead-affordance rule.
const (
	// PreferenceFollowAfterReply makes the reader follow every
	// discussion they reply to.
	PreferenceFollowAfterReply = "followAfterReply"
	// PreferenceFollowAfterCreate makes the reader follow every
	// discussion they start.
	PreferenceFollowAfterCreate = "followAfterCreate"
)

// The logical collection name the plugin owns.
//
// It is upstream's `discussion_user` table — one row per (discussion,
// user) pair — and the port's physical name follows the forum's
// convention (`forum_` plus the logical name).
const statesCollection = "discussion_states"

// The attribute names the plugin contributes.
//
// They are upstream's own names, because the frontend's model reads them
// by name (`discussion.subscription()`, `discussion.lastReadPostNumber()`).
const (
	// AttributeSubscription is the reader's own subscription.
	AttributeSubscription = "subscription"
	// AttributeLastReadPostNumber is the last post the reader has
	// read.
	AttributeLastReadPostNumber = "lastReadPostNumber"
)

// Plugin is the Subscriptions plugin.
type Plugin struct {
	// manifest is the plugin's manifest.
	manifest plugin.Manifest
	// bus is the forum's event bus. The plugin subscribes to it to
	// learn about a post that was written.
	bus *flarumcore.EventBus
	// repo is the forum's repository, used to write the notification.
	repo *repository.Repository
	// physical is the states collection's real name.
	physical string
}

// New returns the Subscriptions plugin.
func New() *Plugin {
	return &Plugin{
		manifest: plugin.Manifest{
			ID:          PluginID,
			Name:        "Subscriptions",
			Version:     Version,
			CoreRequire: ">=2.0.0",
			Deps:        []string{},
			BackendKind: plugin.BackendStaticGo,
			Icon: plugin.Icon{
				BackgroundColor: "#ffea7b",
				Glyph:           "fas fa-star",
			},
		},
	}
}

// Manifest describes the plugin.
func (p *Plugin) Manifest() plugin.Manifest { return p.manifest }

// Register declares the plugin's extenders.
func (p *Plugin) Register(_ context.Context, ext *plugin.Extenders) error {
	p.physical = ext.Registry.Physical(statesCollection)
	p.bus = ext.Bus
	if repo, err := flarumcore.Resolve[*repository.Repository](ext.Container); err == nil {
		p.repo = repo
	}

	// --- layer 1: the migration ---------------------------------------
	ext.AddMigration(plugin.Migration{
		Name: "create_discussion_states",
		Up: func(_ context.Context, app core.App) error {
			return createStatesCollection(app, p.physical)
		},
	})
	ext.AddMigration(plugin.Migration{
		Name: "allow_new_post_notification",
		Up: func(_ context.Context, app core.App) error {
			return allowNotificationKind(app)
		},
	})

	// --- layer 2: the API ----------------------------------------------
	// The subscription is a WRITABLE ATTRIBUTE on the discussion
	// resource, exactly as upstream has it. The read side is an
	// attribute contributor; the write side is the attribute writer the
	// core calls from its PATCH handler.
	//
	// **THE WRITE SIDE IS A NEW CORE SEAM** (`plugin.AttributeWriter`),
	// because upstream has no route for it: the whole write path is
	// `PATCH /api/discussions/{id}` with
	// `data.attributes.subscription`.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeDiscussion,
		Name:     AttributeSubscription,
		Value: func(ctx context.Context, req *plugin.AttributeRequest) (any, error) {
			return p.subscriptionFor(ctx, req.ActorID, req.RecordID)
		},
	})
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeDiscussion,
		Name:     AttributeLastReadPostNumber,
		Value: func(ctx context.Context, req *plugin.AttributeRequest) (any, error) {
			return p.lastReadPostNumberFor(ctx, req.ActorID, req.RecordID)
		},
	})
	ext.AddAttributeWriter(plugin.AttributeWriter{
		Resource: api.TypeDiscussion,
		Name:     AttributeSubscription,
		Write: func(ctx context.Context, req *plugin.AttributeWriteRequest) error {
			return p.writeSubscription(ctx, req)
		},
	})
	ext.AddAttributeWriter(plugin.AttributeWriter{
		Resource: api.TypeDiscussion,
		Name:     AttributeLastReadPostNumber,
		Write: func(ctx context.Context, req *plugin.AttributeWriteRequest) error {
			return p.writeLastReadPostNumber(ctx, req)
		},
	})

	// The notification kind. Both channels: the alert is the bell, and
	// the forum's mail is wired (PocketBase's mailer), so a reply can
	// reach the reader by mail and the reader can refuse that too.
	ext.AddNotificationType(plugin.NotificationType{
		Type:     NotificationType,
		Channels: []string{"alert", "email"},
	})

	// The listing filter: upstream's
	// `Extend\SearchDriver(...)->addFilter(DiscussionSearcher::class,
	// SubscriptionFilter::class)`. It is a clause over the extension's
	// OWN table, and the core does not know that table.
	ext.AddListFilter(plugin.ListFilterContributor{
		Resource: api.TypeDiscussion,
		Name:     "subscription",
		Clause: func(_ context.Context, req *plugin.ListFilterRequest) (dbx.Expression, error) {
			return p.subscriptionClauseFor(req.ActorID, firstValue(req.Values), req.Negated)
		},
	})

	// The listing filter: upstream's
	// `Extend\SearchDriver(...)->addFilter(DiscussionSearcher::class,
	// SubscriptionFilter::class)`. It is a clause over the extension's
	// OWN table, and the core does not know that table.
	ext.AddListFilter(plugin.ListFilterContributor{
		Resource: api.TypeDiscussion,
		Name:     "subscription",
		Clause: func(_ context.Context, req *plugin.ListFilterRequest) (dbx.Expression, error) {
			return p.subscriptionClauseFor(req.ActorID, firstValue(req.Values), req.Negated)
		},
	})

	// The mutator: upstream's
	// `HideIgnoredFromAllDiscussionsPage`. The discussions the reader has
	// ignored vanish from the ALL-DISCUSSIONS page — and only from there.
	ext.AddListMutator(plugin.ListMutatorContributor{
		Resource: api.TypeDiscussion,
		Mutate: func(_ context.Context, req *plugin.ListMutatorRequest) (dbx.Expression, error) {
			return p.ignoredClause(req.ActorID)
		},
	})

	// --- layer 3: the frontend ------------------------------------------
	ext.AddAsset(plugin.AssetBundle{
		PluginID: PluginID,
		Version:  Version,
		Forum:    "plugins/subscriptions/forum.js",
		CSS:      "plugins/subscriptions/style.css",
		// The extension's own catalogue. Without it every `trans()`
		// call in the bundle renders the raw key — the UI shows
		// "flarum-subscriptions.forum.badge.following_tooltip" instead
		// of "Following".
		Locale: "plugins/subscriptions/forum-en.js",
	})

	return nil
}

// Boot runs the plugin's startup work.
//
// The plugin SUBSCRIBES to the event bus here rather than in Register:
// the subscription is a side effect, and Register must not have any.
func (p *Plugin) Boot(_ context.Context, ext *plugin.Extenders) error {
	if ext.Bus == nil {
		return nil
	}

	handler := func(_ context.Context, event flarumcore.Event) {
		p.handlePostCreated(event)
	}

	// A reply notifies the discussion's followers. The event fires for
	// EVENT POSTS too (the `discussionRenamed` and `discussionTagged`
	// rows), and upstream notifies for those as well — its own test
	// `replying_to_a_discussion_with_event_post_as_last_post_sends_
	// reply_notification` confirms it.
	ext.Bus.SubscribeAfter(flarumcore.EventPostCreated, PluginID, 0, handler)

	// Upstream's `FollowAfterReply` and `FollowAfterCreate`: a reader
	// who asked to follow the discussions they write in is subscribed
	// to them.
	//
	// **THE TWO EVENTS ARE SEPARATE.** A reply is a `post.created`, and
	// a new discussion is a `discussion.created` — upstream listens to
	// `Posted::class` and `Started::class` respectively.
	ext.Bus.SubscribeAfter(flarumcore.EventDiscussionCreated, PluginID, 0,
		func(_ context.Context, event flarumcore.Event) {
			p.handleDiscussionCreated(event)
		})

	return nil
}

// Shutdown releases the plugin's resources.
//
// The subscription is removed with the plugin's id as the owner, so a
// disabled plugin leaves no listener behind.
func (*Plugin) Shutdown(_ context.Context, ext *plugin.Extenders) error {
	if ext.Bus != nil {
		ext.Bus.Unsubscribe(PluginID)
	}
	return nil
}
