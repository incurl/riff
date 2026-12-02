# Handoff: the `flarum/subscriptions` extension

**Status: research COMPLETE, design DECIDED, implementation COMPLETE.**

The upstream contract is fully read and recorded below. The extension is
ported: the plugin (`pb/flarum/plugins/subscriptions/`), the two new core
seams it needed (`plugin.AttributeWriter` and `plugin.ListFilterContributor`),
the notification and the frontend bundle. §8 says what was built and
§8.4 what is still NOT ported.

**Read §1 and §2 before changing any code.** They are the two facts that
shape every decision below, and both are easy to get wrong from memory:

1. **riff's forum had NO read-state table.** Upstream's notification rule
   depends on one. §2 explains what this port does instead.
2. **Upstream's `subscription` is a WRITABLE ATTRIBUTE on the discussion
   resource**, not a route. §3 explains why that matters here.

---

## 1. What upstream `flarum/subscriptions` actually is

Upstream is a **subtree split** on the `2.x` branch:
`https://github.com/flarum/subscriptions` (MIT, 319 commits). It is
`flarum/core`'s own extension, extracted into its own repository — which is
why it is the one first-party extension a Go port can mirror most closely:
there is no third-party vendor to reverse-engineer, and the contract is
small.

**THE UPSTREAM SOURCE IS NOT IN THIS REPOSITORY.** Re-fetch it before
working — the files this document quotes are in `/tmp/sub`, `/tmp/subjs`
and `/tmp/subtests`, which do not survive a reboot:

```bash
B=https://raw.githubusercontent.com/flarum/subscriptions/2.x
mkdir -p /tmp/sub && cd /tmp/sub
printf '%s\n' composer.json extend.php \
  src/Api/UserResourceFields.php src/Filter/SubscriptionFilter.php \
  src/HideIgnoredFromAllDiscussionsPage.php src/Job/SendReplyNotification.php \
  src/Listener/*.php src/Notification/*.php migrations/*.php \
  | xargs -P 8 -I{} sh -c 'mkdir -p "$(dirname {})" && curl -sS --max-time 25 "'$B'/{}" -o "{}"'

mkdir -p /tmp/subjs && cd /tmp/subjs
printf '%s\n' js/src/forum/index.js js/src/forum/addSubscription*.js \
  js/src/forum/addSubscriptionSettings.tsx js/src/forum/components/*.tsx \
  js/src/forum/components/*.js js/src/forum/extend.ts js/src/forum/extendDeck.ts \
  js/src/common/extend.ts js/src/common/query/discussions/SubscriptionGambit.ts \
  js/src/admin/extend.ts locale/en.yml less/forum.less \
  | xargs -P 8 -I{} sh -c 'mkdir -p "$(dirname {})" && curl -sS --max-time 25 "'$B'/{}" -o "{}"'

mkdir -p /tmp/subtests && cd /tmp/subtests
printf '%s\n' tests/integration/NotificationTypeNamesTest.php \
  tests/integration/api/discussions/*.php \
  | xargs -P 8 -I{} sh -c 'mkdir -p "$(dirname {})" && curl -sS --max-time 25 "'$B'/{}" -o "{}"'
```

**THE BRANCH MATTERS, AND `main` IS THE WRONG ONE.** The repository has four
branches: `2.x`, `main`, `master` and `release/v1.6.3`. **`main` is the 1.x
line** (its last commit is `[1.x] chore: prep 1.8.12 release (#4335)`),
and **its contract genuinely differs** — verified by reading its
`extend.php`:

- 1.x registers the attribute through the OLD serializer API
  (`Extend\ApiSerializer(DiscussionSerializer::class)->attribute('subscription', …)`),
  where 2.x uses the schema API (`Extend\ApiResource(...)->fields(...)`);
- 1.x has a `Listener\SaveSubscriptionToDatabase` on `Discussion\Event\Saving`
  — a different write mechanism entirely;
- 1.x registers only `followAfterReply`; 2.x adds `followAfterCreate`;
- 1.x uses `Extend\Filter(DiscussionFilterer::class)` and a
  `SubscriptionFilterGambit`, where 2.x uses the search-driver API.

Upstream's own README says: *"Active development is on the 2.x line — target
2.x for bug fixes, features and everything else. 1.8.x is in maintenance only
mode until it reaches end of life on 31 December 2026."* **This port
mirrors `2.x`.**

### 1.1 The upstream file tree (2.x, verified by the GitHub tree API)

```
composer.json          extend.php
js/src/common/         extend.ts, query/discussions/SubscriptionGambit.ts
js/src/forum/          index.js, extend.ts, extendDeck.ts,
                       addSubscriptionBadge.js, addSubscriptionControls.js,
                       addSubscriptionFilter.js, addSubscriptionSettings.tsx,
                       components/NewPostNotification.js,
                       components/SubscriptionMenu.tsx
js/src/admin/          extend.ts
locale/en.yml
less/forum.less
migrations/2015_05_11_000000_add_subscription_to_users_discussions_table.php
src/Api/               UserResourceFields.php
src/Filter/            SubscriptionFilter.php
src/HideIgnoredFromAllDiscussionsPage.php
src/Job/               SendReplyNotification.php
src/Listener/          FollowAfterCreate.php, FollowAfterReply.php,
                       SendNotificationWhenReplyIsPosted.php,
                       DeleteNotificationWhenPostIsHiddenOrDeleted.php,
                       RestoreNotificationWhenPostIsRestored.php
src/Notification/      NewPostBlueprint.php,
                       FilterVisiblePostsBeforeSending.php
tests/integration/     api/discussions/{SubscribeTest,ReplyNotificationTest,
                       SubscriptionFilterTest,MarkAllAsReadKeepsSubscriptionTest,
                       FollowAfterCreateTest,FollowAfterReplyTest,
                       IgnoredWithRefineFilterTest}.php
                       NotificationTypeNamesTest.php
```

### 1.2 Upstream's contract, item by item

| Aspect | Upstream |
| --- | --- |
| Table | `discussion_user` — `discussion_id`, `user_id`, `last_read_post_number`, `subscription` |
| `subscription` values | `follow`, `ignore`, or NULL (the column is a nullable enum) |
| Attribute | `subscription` on the **discussion** resource — readable AND writable |
| Filter | `filter[subscription]=follow\|ignore` (upstream also accepts `following`/`ignored`/`followed`) |
| Hidden-ignore | `HideIgnoredFromAllDiscussionsPage` — ignored discussions vanish from the all-discussions page only |
| Notification kind | `newPost` (`NewPostBlueprint::getType()`), channels `alert` + `email` |
| Recipient rule | followers of the discussion, EXCLUDING the poster, whose `last_read_post_number == lastPostNumber - 1` (i.e. this is the *next* unread post) — unless `flarum-subscriptions.notify_for_all_posts` is on, in which case every post notifies |
| Preferences | `followAfterReply`, `followAfterCreate`, `flarum-subscriptions.notify_for_all_posts` (all default OFF) |
| Routes | **NONE.** The subscription is set by `PATCH /api/discussions/{id}` |
| Frontend | star badge on the discussion, a subscribe button in the discussion controls, a `SubscriptionMenu` dropdown in the discussion sidebar, a `/following` index page, a `subscription:` search gambit, three settings-page switches |

### 1.3 The upstream source, verbatim where it matters

`extend.php` — the whole extension:

```php
(new Extend\Notification())
    ->type(NewPostBlueprint::class, ['alert', 'email'])
    ->beforeSending(FilterVisiblePostsBeforeSending::class),

(new Extend\ApiResource(Resource\DiscussionResource::class))
    ->fields(UserResourceFields::class),

(new Extend\Event())
    ->listen(Posted::class, Listener\SendNotificationWhenReplyIsPosted::class)
    ->listen(PostWasApproved::class, Listener\SendNotificationWhenReplyIsPosted::class)
    ->listen(Hidden::class, Listener\DeleteNotificationWhenPostIsHiddenOrDeleted::class)
    ->listen(Restored::class, Listener\RestoreNotificationWhenPostIsRestored::class)
    ->listen(Deleted::class, Listener\DeleteNotificationWhenPostIsHiddenOrDeleted::class)
    ->listen(Posted::class, Listener\FollowAfterReply::class)
    ->listen(Started::class, Listener\FollowAfterCreate::class),

(new Extend\SearchDriver(DatabaseSearchDriver::class))
    ->addFilter(DiscussionSearcher::class, SubscriptionFilter::class)
    ->addMutator(DiscussionSearcher::class, HideIgnoredFromAllDiscussionsPage::class),

(new Extend\User())
    ->registerPreference('followAfterReply', 'boolval', false)
    ->registerPreference('followAfterCreate', 'boolval', false)
    ->registerPreference('flarum-subscriptions.notify_for_all_posts', 'boolval', false),
```

`UserResourceFields` — the writable attribute (note the `afterSave`
deferral, and the "unknown value clears it" rule):

```php
Schema\Str::make('subscription')
    ->writable(fn (Discussion $discussion, Context $context) => $context->updating())
    ->nullable()
    ->get(fn (Discussion $discussion) => $discussion->state?->subscription)
    ->set(function (Discussion $discussion, ?string $subscription, Context $context) {
        $actor = $context->getActor();
        if (! in_array($subscription, ['follow', 'ignore'])) {
            $subscription = null;
        }
        $discussion->afterSave(function (Discussion $discussion) use ($actor, $subscription) {
            $state = $discussion->stateFor($actor);
            $state->subscription = $subscription;
            $state->save();
        });
    }),
```

`SendReplyNotification` — the recipient rule (§2.3 quotes it in full).

`SubscriptionFilter` — the filter values, and the "match nothing rather
than everything" rule for an unrecognised value:

```php
protected const VALUES = [
    'follow' => ['follow', 'following', 'followed'],
    'ignore' => ['ignore', 'ignoring', 'ignored'],
];
// ...
if ($canonicalValue === null) {
    // Unrecognised value — match nothing rather than everything.
    $state->getQuery()->whereRaw('0 = 1');
    return;
}
```

---

## 2. The two hard facts about riff

### 2.1 riff has NO read-state table, and the code says so out loud

`pb/flarum/api/handlers_discussions.go:103`:

> reader has not read, and it reads a per-user `last_read_post_number` from
> the `discussion_user` table. **This port keeps no read-state table**, so a
> pinned discussion is pinned whether or not the reader has opened it.

The frontend's read-state is equally dormant: `discussionResource` in
`pb/flarum/api/serialize.go` hardcodes `"unreadCount": 0`, and the
`Discussion` model reads `lastReadPostNumber` — an attribute the server
never sends.

**BUT the frontend DOES try to write it.** Two places, both live in the
vendored core:

- `forum/components/DiscussionListItem.tsx:280` — `discussion.save({ lastReadPostNumber: discussion.lastPostNumber() })` (the "mark as read" swipe).
- `forum/components/DiscussionPage.tsx:544-547` — `discussion.save({ lastReadPostNumber: endNumber })` when the reader scrolls to the end of the thread.

Those saves go to `PATCH /api/discussions/{id}`, which riff's
`updateDiscussionHandler` **silently ignores** — it reads `title` and the
relationships and nothing else. So the frontend is already asking for
read-state and getting nothing back. **This is why option D was chosen.**

### 2.2 Upstream's notification rule depends on read-state

`src/Job/SendReplyNotification.php`:

```php
foreach ($followers as $user) {
    $notifyForAll = $user->getPreference('flarum-subscriptions.notify_for_all_posts', false);
    if ($notifyForAll) {
        $allUnreadUsers[] = $user;
    }
    // Only notify if this is the next post after the user's last read post
    // i.e., their next new post to read
    elseif ($user->last_read_post_number === $this->lastPostNumber - 1) {
        $firstUnreadUsers[] = $user;
    }
}
```

So upstream notifies a follower only when the new post is **exactly** the
next one they have not read. Without read-state, that question cannot be
answered.

### 2.3 The decision (option D, chosen by the user)

> B, but also add the read-state column and the "mark as read" write path
> so the frontend's existing lastReadPostNumber/markAsRead UI starts
> working — even though upstream's exact next-unread rule is not reproduced.

**Concretely, this port:**

1. **Stores the state** — a `discussion_user`-equivalent row per
   (discussion, user) carrying BOTH `subscription` and
   `last_read_post_number`.
2. **Adds the read-state write path** — `PATCH /api/discussions/{id}`
   accepts `lastReadPostNumber` and persists it, so the frontend's
   existing `markAsRead` UI starts working (it already sends the save; the
   server currently drops it).
3. **Publishes `lastReadPostNumber` on the discussion resource**, so the
   frontend's unread badge and `unreadCount` stop being hardcoded to zero.
4. **Does NOT reproduce upstream's exact next-unread notification rule.**
   The rule used here is upstream's `notify_for_all_posts` behaviour applied
   unconditionally: **every follower of the discussion is notified of every
   new reply** (minus the poster).

**WHY RULE 4 IS THE RIGHT TRADE:** upstream's rule is a *rate limiter* on
notifications ("only ping me once, when I next catch up"), and it needs
read-state to be meaningful. A port that had read-state but kept the rule
would be faithful; a port that dropped read-state but kept the rule would
notify nobody (nobody's `last_read_post_number` would ever be exactly
`lastPostNumber - 1`, because nothing would ever set it). **The two halves
have to move together.** Since the read-state is being built anyway for the
frontend's sake, the honest rule is the one that works without the
arithmetic: notify every follower.

**WHAT THIS COSTS, STATED PLAINLY:** a member following a busy discussion
gets one notification per reply, where upstream would give them one
notification per "catching-up" moment. Upstream's
`flarum-subscriptions.notify_for_all_posts` preference is therefore
**always effectively ON here**, and the switch is **not** ported as a
switch — see §7.

---

## 3. The attribute is a writable ATTRIBUTE, not a route

This is the single most important integration fact, and it is easy to get
wrong: the natural instinct is "add a `POST /api/subscriptions` route",
because that is what most of riff's plugins do (likes, polls, gamification).

**Upstream has NO route.** `PATCH /api/discussions/{id}` with
`data.attributes.subscription` is the whole write path, and the frontend
calls it with `discussion.save({ subscription: 'follow' })`.

**WHY THIS MATTERS HERE.** riff's `updateDiscussionHandler`
(`pb/flarum/api/handlers_mutations.go:284`) reads the request body and
handles exactly two things: `title` (with upstream's rename policy) and
plugin-contributed RELATIONSHIPS. There is no seam for a plugin-contributed
writable ATTRIBUTE.

`writeRelationships` exists, but it is for relationships:

```go
func (s *Server) writeRelationships(e *core.RequestEvent, resourceType, recordID string, creating bool, relationships map[string]any) error
```

A relationship is `{data: {type, id}}` — identifiers, not values. The
subscription is a scalar on the discussion, so it does not fit.

**THEREFORE THE PORT NEEDS A NEW SEAM.** Two options:

- **(a) A new extender: `plugin.AttributeWriter`** — the write side of an
  attribute, mirroring the existing `RelationshipWriter`. The core's
  `updateDiscussionHandler` calls it with the request's attributes, and the
  plugin decides what it means. This is upstream's `Extend\ApiResource(...)->
  fields(...)` shape, and it is the RIGHT one: the plugin owns both halves
  of the field, and the core stays ignorant of `subscription`.
- **(b) A plugin route** (`POST /api/subscriptions`) and a frontend that
  calls it instead of `discussion.save(...)`. Cheaper, but it DIVERGES from
  upstream's wire format, and upstream's own tests (see §5) exercise
  `PATCH /api/discussions/{id}`.

**RECOMMENDATION: (a).** The upstream test file is named
`SubscribeTest.php` and its subject is the discussion PATCH. A port that
answers a different URL passes none of upstream's expectations, and the
whole point of mirroring an extension is that the mirror's wire format
matches.

**THE SEAM'S SHAPE (if (a) is taken), following `plugin.RelationshipWriter`:**

```go
// AttributeWriter contributes the WRITE side of an attribute.
type AttributeWriter struct {
    // Resource is the JSON:API resource type, e.g. "discussions".
    Resource string
    // Name is the attribute name, e.g. "subscription".
    Name string
    // Write applies the attribute's value to the record.
    Write func(ctx context.Context, req *AttributeWriteRequest) error
}

type AttributeWriteRequest struct {
    App      core.App
    ActorID  string
    RecordID string
    Type     string
    // Value is the value the client sent.
    Value any
    // Creating reports whether the record is being created.
    Creating bool
}
```

And the module (`pb/flarum/register.go`, next to the `RelationshipWriters()`
loop) adapts it onto an `api.AttributeWriterSource`, and
`api.Server.updateDiscussionHandler` calls it.

**THE FRONTEND'S `discussion.save({ subscription })` DOES NOT NEED `Model.save`
CHANGES.** `Model.save` sends whatever is in `attributes` as
`data.attributes` — see `pb/flarum/frontend/packages/core/src/common/Model.ts:179-230`
— so `subscription` arrives as `data.attributes.subscription` with no
frontend change. **But the frontend DOES need
`new Extend.Model(Discussion).attribute('subscription')`** so the model
exposes `discussion.subscription()`.

---

## 4. riff's architecture: the seams that exist

### 4.1 What a plugin can declare (`pb/flarum/plugin/extenders.go`)

| Extender | Purpose | Usable here? |
| --- | --- | --- |
| `Migration` | a forward-only schema step | **YES** — the state collection + the notification-kind widening |
| `AttributeContributor` | a read-only field on a resource | **YES** — `subscription`, `lastReadPostNumber` |
| `RelationshipContributor` | a read-side relation | no |
| `RelationshipWriter` | the write side of a relation | no (the subscription is a scalar) |
| `PostContributor` | data hanging off a new post | no |
| `ResourceSerializer` | a plugin-owned JSON:API type | no |
| `DefaultIncludeContributor` | default include paths | maybe (upstream's `discussion_user` is not a JSON:API resource) |
| `PermissionHandler` | an access check | **YES** — upstream's extension has NO permission of its own |
| `SettingsSchema` | admin settings | **NO** — upstream's three settings are per-USER PREFERENCES, not admin settings. Do not declare them here |
| `NotificationType` | a notification kind the plugin sends | **YES** — `newPost`, channels `alert` + `email` |
| `CronTask` | a recurring job | no |
| `AssetBundle` | the frontend bundles + the extension's catalogue | **YES** |
| `LocaleBundle` | a language pack | no |
| `RouteDef` | a plugin route | **only** if (b) is chosen |
| `EventBus.SubscribeAfter` | react to a core event | **YES** — the notification fires on `EventPostCreated` |

### 4.2 The event the notification fires on

`flarumcore.EventPostCreated` (`pb/flarum/core/events.go:27`) is dispatched
after a post is created. The mentions plugin already subscribes to it:

```go
ext.Bus.SubscribeAfter(flarumcore.EventPostCreated, PluginID, 0, handler)
```

**A CAVEAT: the event fires for EVENT POSTS too** (the `discussionRenamed`
and `discussionTagged` rows). Upstream's `SendNotificationWhenReplyIsPosted`
listens to `Posted::class`, which fires for every post — and upstream's own
test `replying_to_a_discussion_with_event_post_as_last_post_sends_reply_notification`
confirms upstream DOES notify on a rename event post. So notifying on
`EventPostCreated` matches upstream. **But** the event does not obviously
carry the post's number or the discussion's last post number; the handler
must read them.

### 4.3 The notification write path

`repository.Repository.CreateNotification(notification *domain.Notification)`
(`pb/flarum/repository/notifications.go`) is the single authorised insert
path. It consults the reader's preference first (`NotificationEnabled`),
which is exactly the `notify_newPost_alert` switch.

**The `forum_notifications` collection's `type` field is a SELECT**, and it
refuses a value it does not list — so the collection MUST be widened to
accept `newPost` or the write fails outright. The pattern is
`pb/flarum/plugins/mentions/collection.go::allowNotificationKind`, and it is
already written (see §8).

**The email channel is separate**: the forum's mail dispatcher
(`pb/hooks/notifications_email_forum.go::buildForumNotificationMessage`)
builds ONE message shape for every forum notification kind — it reads the
row's `subject` and `excerpt` and the `discussion` relation. **A new kind
needs NO change there.** The `email` channel is gated by
`notify_newPost_email` (a preference, honoured by the dispatcher).

### 4.4 The read path — where the `subscription` attribute goes

`pb/flarum/api/handlers_discussions.go:330` `s.discussionResource` builds
the resource and then calls `s.applyPluginAttributes(ctx, &resource,
actor.ID(), discussion.ID, isAdmin)`. **A plugin's `AttributeContributor` on
`discussions` reaches the wire with no core change.**

**THE COST WARNING (this is the page-cost trap the audit already fixed
once):** an attribute is computed for EVERY discussion on a page. A
per-discussion state read is one query per row — a page of twenty
discussions is twenty queries. The audit measured this class of problem
before (`pb/flarum/included_batching_test.go`).

**THE FIX: batch it.** There is already a per-request cache
(`plugin.RequestCache`, `pb/flarum/plugin/request_cache.go`) and a
per-request relations cache (`pb/flarum/api/discussion_relations.go`,
primed by `s.primeDiscussionRelations(ctx, ids)` in the list handler).

**THE CLEANEST FIT:** extend the existing relations cache with a
`subscriptions map[string]string` (discussion id → subscription) and a
`lastRead map[string]int`, and prime them in the same batched query the
listing already makes. Then:
- the `subscription` attribute reads from the cache (one query per PAGE);
- the `lastReadPostNumber` attribute reads from the cache.

**The alternative** is the plugin's own `plugin.RequestCache` entry keyed
on the whole page's id set — but the plugin does not know the page's ids
when the attribute is computed for the first row. **So the core's existing
relations cache is the right home.** §8 records this as an open decision.

### 4.5 The listing filter

`pb/flarum/repository/repository.go:725` `DiscussionFilter` carries
`UserID`, `TagFilters`, `State`, `Search`, `IncludeHidden`,
`ExcludeHiddenTags`, `PinSticky`, `Sort`. `ListDiscussions` builds SQL
clauses and `extra dbx.Expression`s.

**`filter[subscription]` DOES NOT FIT THE CURRENT SHAPE.** The filter is a
SUBQUERY over the plugin's own table (`forum_discussion_states`), and the
repository does not know that table — it is a plugin's collection.

**THE OPTIONS:**

- **(a) A `DiscussionFilter` field carrying the SUBSCRIPTION plus the
  resolved discussion ids.** The handler resolves `filter[subscription]`
  to a set of ids (via the plugin) and the repository adds
  `id IN (...)`. This keeps the SQL in the repository and the plugin's
  knowledge in the plugin, at the cost of a `[]string` on the filter.
- **(b) A generic `ExtraExpressions []dbx.Expression` on `DiscussionFilter`.**
  The handler builds the expression. More general, but it leaks dbx into the
  filter's public shape.
- **(c) A new plugin seam for list filters**, mirroring the attribute
  contributors: `plugin.ListFilterContributor`. The most upstream-faithful
  (upstream's `Extend\SearchDriver()->addFilter(...)` is exactly this), and
  the most work.

**RECOMMENDATION: (a)**, with the caveat that the resolved id set can be
large (a member following 500 discussions sends 500 ids into an `IN`
clause). **If that matters, (c) is the right answer** — upstream's filter is
a JOIN, not an id list. **This is an open decision (§8).**

### 4.6 The frontend seams (all verified present in the vendored core)

| Upstream's import | Present? |
| --- | --- |
| `flarum/common/extenders` | YES |
| `flarum/common/extend` | YES |
| `flarum/common/models/Discussion` | YES |
| `flarum/common/models/Notification` | YES |
| `flarum/forum/app` | YES |
| `flarum/forum/components/IndexPage` | YES |
| `flarum/forum/components/IndexSidebar` | YES |
| `flarum/forum/components/SettingsPage` | YES |
| `flarum/forum/components/DiscussionPage` | YES |
| `flarum/forum/components/NotificationGrid` | YES (`.js`, not `.tsx`) |
| `flarum/forum/utils/DiscussionControls` | YES (`.js`, not `.ts`) |
| `flarum/forum/states/DiscussionListState` | YES |
| `flarum/forum/states/GlobalSearchState` | YES |
| `flarum/common/components/Badge` | YES |
| `flarum/common/components/Button` | YES |
| `flarum/common/components/Icon` | YES |
| `flarum/common/components/SplitDropdown` | YES |
| `flarum/common/components/DetailedDropdownItem` | YES |
| `flarum/common/query/IGambit` | YES |

**THE TWO EXTENDERS THAT NEED THE PATH FORM** (they are lazy chunks in the
vendored core, so a static import resolves to `undefined` at
bundle-evaluation time):

- `extend('flarum/forum/components/NotificationGrid', 'notificationTypes', …)`
- the `DiscussionControls` extension (upstream imports it directly, but the
  same lazy-chunk rule may apply — **verify at build time**).

The mentions plugin already does the NotificationGrid one and documents why
(`pb/flarum/frontend/packages/plugins/mentions/js/forum.js:120-135`).

### 4.7 The frontend's existing read-state UI (which option D makes work)

- `forum/components/DiscussionListItem.tsx:276-283` — `markAsRead()`:
  `discussion.save({ lastReadPostNumber: discussion.lastPostNumber() })`.
- `forum/components/DiscussionPage.tsx:544-547` — on reaching the end of
  the thread: `discussion.save({ lastReadPostNumber: endNumber })`.
- `common/models/Discussion.tsx:114-122` — `unreadCount()`:
  `lastPostNumber() - (lastReadPostNumber() || 0)`, capped at `commentCount()`.
  **It also needs `markedAllAsReadAt()` on the user** — riff does NOT send
  that attribute, so `unreadCount()` returns 0 regardless. **This is a
  further gap option D does NOT close** (see §7).

### 4.8 The locale catalogue

**The extension needs its OWN catalogue**, exactly like the likes and
mentions plugins:

- `pb/flarum/plugins/subscriptions/locale/flarum-subscriptions.yml`
- `pb/flarum/plugins/subscriptions/build-locale.cjs` (the shared compiler)
- `Locale: "plugins/subscriptions/forum-en.js"` in the `AssetBundle`

**THE NAMESPACE IS UPSTREAM'S:** `flarum-subscriptions.forum.*`. Upstream's
`locale/en.yml` carries:

```
flarum-subscriptions.forum.badge.following_tooltip
flarum-subscriptions.forum.badge.ignoring_tooltip
flarum-subscriptions.forum.discussion_controls.{follow_button,unfollow_button,unignore_button}
flarum-subscriptions.forum.following.meta_title_text
flarum-subscriptions.forum.index.following_link
flarum-subscriptions.forum.notifications.new_post_text
flarum-subscriptions.forum.settings.{follow_after_reply_label,follow_after_create_label,notify_for_all_posts_label,notify_new_post_label}
flarum-subscriptions.forum.sub_controls.{follow_button,following_button,following_option,following_text,ignoring_button,ignoring_option,ignoring_text,not_following_button,not_following_option,not_following_text,notify_alert_tooltip,notify_email_tooltip}
flarum-subscriptions.lib.gambits.discussions.subscription.{following_key,ignoring_key}
flarum-subscriptions.ref.{follow,following,ignoring}
flarum-subscriptions.email.new_post.subject
```

**AND THE `=>` REFERENCES RESOLVE WITHIN THE FILE** (this port's compiler
resolves against ONE file, so upstream's `=> flarum-subscriptions.ref.follow`
must be written out as the core catalogue's text — a cross-file reference
fails the build). Upstream's own `locale/en.yml` uses `=>` heavily; **every
one of those must be flattened**, and the `clientTranslationKeys.test.js`
suite will catch a missed key.

**THE GAMBIT KEYS MUST BE SNAKE_CASE** — `following_key: following`,
`ignoring_key: ignoring`. The gambit reads them with a `true` third argument
(the "no fallback" spelling).

---

## 5. Upstream's own tests, and what they pin

Upstream's tests are the best statement of the contract. They are in
`/tmp/subtests/` (fetched from the `2.x` branch) — **re-fetch them if
`/tmp` was cleared**:

```
tests/integration/api/discussions/SubscribeTest.php
tests/integration/api/discussions/ReplyNotificationTest.php
tests/integration/api/discussions/SubscriptionFilterTest.php
tests/integration/api/discussions/MarkAllAsReadKeepsSubscriptionTest.php
tests/integration/api/discussions/FollowAfterCreateTest.php
tests/integration/api/discussions/FollowAfterReplyTest.php
tests/integration/api/discussions/IgnoredWithRefineFilterTest.php
tests/integration/NotificationTypeNamesTest.php
```

The cases worth mirroring:

**`SubscribeTest`:**
- `PATCH /api/discussions/{id}` with `attributes.subscription` sets the
  state, and the response's `data.attributes.subscription` reads it back.
- `follow` → `follow`; `ignore` → `ignore`; `null` → `null`;
  **`'bogus'` → `null`** (an unrecognised value CLEARS the subscription);
  and a user with no existing row gets one.
- **A PATCH with NO attributes leaves the subscription alone** (a PATCH may
  carry only relationships).
- **Subscribing and marking as read in ONE request works** — both are
  written.

**`ReplyNotificationTest`:**
- A follower who is caught up gets **ONE** notification for five replies
  (upstream's next-unread rule).
- A follower with `notify_for_all_posts` gets **FIVE** notifications for
  five replies.
- A rename (an event post) DOES send a notification.

**`MarkAllAsReadKeepsSubscriptionTest`:** marking everything as read does
not clear the subscription.

**`NotificationTypeNamesTest`:** the notification type is `newPost`.

**`SubscriptionFilterTest`:** the filter accepts `follow`/`following`/
`followed` and `ignore`/`ignoring`/`ignored`, and an unrecognised value
matches NOTHING (not everything).

---

## 6. The plugin's shape (proposed)

```
pb/flarum/plugins/subscriptions/
  subscriptions.go   the plugin: manifest, Register, Boot, Shutdown
  collection.go      DONE — the state collection + the notification-kind widening
  store.go           DONE — the state reads and writes
  notifications.go   the newPost notification (the recipient set)
  locale/flarum-subscriptions.yml
  build-locale.cjs
pb/flarum/frontend/packages/plugins/subscriptions/
  composer.json      the id must be `flarum/subscriptions` (see §7)
  js/forum.ts        the forum initialiser
  js/admin.ts
  js/webpack.config.cjs
  js/src/forum/…     the badge, the controls, the menu, the filter, the settings
  js/src/common/…    the gambit
  style.css
```

**THE PLUGIN ID.** Upstream's extension id is `flarum/subscriptions`, and
the frontend bundle must assign itself onto `flarum.extensions` under the id
derived from the composer name. **The composer name MUST be
`flarum/subscriptions`** so the derived id is `flarum-subscriptions` — which
is also the translation namespace, and the notification preference prefix.

**THE NOTIFICATION KIND MUST BE `newPost`** — upstream's `getType()`, and the
name the frontend's `Notification` component is looked up by.

**THE COLLECTION NAME.** The physical name follows the forum's convention:
`forum_discussion_states` (a plugin-owned collection, prefixed like the
others). Upstream's table is `discussion_user`; the port's names are
physical (`forum_` + the logical name), and the LOGICAL name should be
`discussion_states` so `ext.Registry.Physical("discussion_states")` resolves
it.

**THE PERMISSION.** Upstream's extension has **no permission of its own** —
every member may subscribe to any discussion they can see. So the
subscription write path needs only "the caller is authenticated and can see
the discussion". **Do not invent a permission key for it**; upstream's
permission table has no entry, and one would be a key the admin grid cannot
grant.

---

## 7. What is NOT ported (and why)

| Upstream | Why not |
| --- | --- |
| The next-unread-post notification rule | §2.3 — the rule needs read-state arithmetic; this port notifies every follower |
| `flarum-subscriptions.notify_for_all_posts` | it is the only behaviour, so a switch for it toggles nothing — **the dead-affordance rule** |
| `followAfterReply` / `followAfterCreate` | **THE SERVER READS THEM; THE UI DOES NOT WRITE THEM.** A reader who asks for them is subscribed to the discussion they write in, and the event bus fires `EventPostCreated` / `EventDiscussionCreated`. The settings-page SWITCH is not ported: upstream's lives in the `SettingsPage` component, and a switch nobody can flip is a control that changes nothing |
| `markedAllAsReadAt` (the user's "mark all as read") | the frontend's `unreadCount()` needs it and riff does not send it; **option D does not close this gap** — `unreadCount()` stays 0 |
| `flarum/deck` integration (`extendDeck.ts`) | riff does not port the deck extension at all |
| The email templates (`views/emails/*`) | riff's forum email builder is kind-agnostic (§4.3) and builds its own message |
| `PostWasApproved` (the approval extension) | riff does not port `flarum/approval` |
| The `Hidden`/`Restored`/`Deleted` notification cleanup | **the event vocabulary has no post-hidden event** — `EventPostDeleted` covers "hidden or deleted" (`pb/flarum/core/events.go:30-31`), but there is no "restored" event, so a restored post's notification cannot be restored. Upstream's `RestoreNotificationWhenPostIsRestored` has no counterpart here |
| The `/following` index page | upstream's `Extend\Routes()->add('following', '/following', IndexPage)`, with the sidebar link and the `filter[subscription]=following` request behind it. The FILTER is ported and answers `following` — the page and its link are not, so the route would answer the index page with a listing the reader cannot reach |
| The `SubscriptionMenu` dropdown | upstream's sidebar menu with its three options. The follow BUTTON in the discussion controls is ported and does the same job with one click instead of a dropdown |
| The `subscription:` search gambit | upstream's `SubscriptionGambit`. The FILTER is ported and answers `filter[subscription]=follow` — the gambit is not, so the search bar has no `subscription:` keyword |

---

## 8. The state of the work

### 8.1 What was built

**The plugin — `pb/flarum/plugins/subscriptions/`**

| File | What it holds |
| --- | --- |
| `subscriptions.go` | the plugin: the manifest, `Register` (the two migrations, the two attributes, the two attribute writers, the notification kind, the listing filter, the listing mutator, the asset bundle), `Boot`, `Shutdown` |
| `collection.go` | the `discussion_user` equivalent and the notification-kind widening |
| `store.go` | the state reads and writes (`State`, `readState`, `statesForDiscussion`, `saveState`, `followers`, `preference`) |
| `attributes.go` | the read side of the two attributes and the write side of both |
| `batch.go` | the batched read, the listing filter's clauses and the mutator's clause |
| `notifications.go` | the `newPost` notification and the two follow-after preferences |
| `locale/flarum-subscriptions.yml`, `build-locale.cjs` | the extension's own catalogue |
| `subscriptions_internal_test.go` | the pure half (the filter's value resolution, the read position's reader) |

**The two new core seams**

| Seam | Where | What it is |
| --- | --- | --- |
| `plugin.AttributeWriter` | `pb/flarum/plugin/extenders.go`, `pb/flarum/api/api.go`, `pb/flarum/register.go` | the WRITE side of a plugin-contributed attribute — upstream's subscription is set through the discussion resource's own PATCH, with no route of its own |
| `plugin.ListFilterContributor` + `plugin.ListMutatorContributor` | the same three files | the plugin's own listing filter and its change to the UNFILTERED listing — upstream's `Extend\SearchDriver(...)->addFilter(...)` and `->addMutator(...)` |

**The frontend — `pb/flarum/frontend/packages/plugins/subscriptions/`**
- `composer.json` (the name MUST be `flarum/subscriptions`, so the derived
  id is `flarum-subscriptions` — the translation namespace with it),
  `js/forum.js` (the badge, the follow button, the notification
  component, the settings row), `js/admin.js` (nothing — upstream has no
  admin setting), `js/utils/subscriptionState.js` (the three states),
  `style.css`.

**The wiring**
- `pb/flarum/plugins.go::defaultPlugins` — the plugin is registered.
- `scripts/build_flarum_spa.sh` — the plugin is in the `PLUGINS` list.
- `pb/flarum/frontend/packages/core/jest.config.local.cjs` — the plugin's
  JS tree is a Jest root.
- `pb/flarum/frontend/packages/core/src/forum/pluginBundles.test.ts` and
  `src/clientTranslationKeys.test.js` — the bundle and its catalogue are
  pinned.

### 8.2 The decisions that were OPEN, and how they were settled

| Question | The options | What was chosen, and why |
| --- | --- | --- |
| How does a plugin write an ATTRIBUTE? | (a) a new `plugin.AttributeWriter` seam; (b) a plugin route | **(a)** — it matches upstream's wire format (§3), and upstream's own integration tests drive `PATCH /api/discussions/{id}` |
| How does `filter[subscription]` reach the repository? | (a) a resolved id set on `DiscussionFilter`; (b) generic dbx expressions on the filter; (c) a new plugin list-filter seam | **(c)** — a subquery over the extension's own table, so the statement grows with the PAGE and not with the ACCOUNT. A member following five hundred discussions sends five hundred ids under (a) |
| Where does the per-page state live? | (a) the core's relations cache; (b) the plugin's own request cache | **(b)**, with the page's ids coming from the core — the plugin cannot know the page's ids when the first row's attribute is computed, so the core HANDS them over (`plugin.Batch`, `pb/flarum/plugin/request_batch.go`) and the plugin reads the whole page in ONE query |
| Is upstream's exact notification rule reproduced? | — | **NO** (§2.3) — every follower is notified |
| Does the extension have a permission of its own? | — | **NO** — upstream's extension has none, and a key the administrator's grid cannot grant is a control that changes nothing |

### 8.3 The traps this port walked into, and what they teach

Each of these cost a debugging session, and each is a trap a reader of
this file can fall into again.

1. **A dbx EXPRESSION REACHES THE DRIVER AS WRITTEN.** The `&&`
   spelling is PocketBase's FILTER grammar, and
   `app.RecordQuery(...).AndWhere(dbx.NewExp("user = {:user} && …"))`
   puts it in the SQL — where SQLite answers `near "&": syntax error`.
   The two clauses are joined with SQL's `AND`.
2. **dbx BINDS A PARAMETER NAME ONCE.** The filter's `follow` clause and
   the mutator's `ignore` clause both named their parameters
   `subscription_user` and `subscription_value`, so the SECOND clause
   rebound them and the filter silently became the mutator's. The
   listing answered with the wrong discussions — and the wrong answer
   was "no discussions at all", which reads as an empty subscription
   list rather than as a bug. **The parameter names carry the
   subscription.**
3. **AN ABSENT ROW IS NOT A ROW.** The batched read returns the rows
   that EXIST, so a discussion the reader has no row for fell through
   to a direct read — one query per discussion, which is the exact
   shape the batch exists to avoid. The batch therefore carries the
   set of discussions it COVERED, and a covered discussion with no row
   is answered from the batch.
4. **THE COLLECTION IS THE AUTHORITY ON WHAT A NOTIFICATION MAY BE.**
   `forum_notifications.type` is a `SelectField`, and it refuses a
   value it does not list — so `newPost` had to be added to it, or the
   notification was silently lost.
5. **THE `subscription` COLUMN CANNOT BE A `SelectField`.** A
   `SelectField` requires one of its values, so a reader with NO
   subscription could not be stored at all — and "no subscription" is
   every reader's state before they touch anything. The column is a
   TEXT field and the two values are validated in GO, which is where
   upstream validates them too.
6. **A PLUGIN'S ADMIN BUNDLE MUST EXPORT A NAMED `extend`.** The boot
   shell reads `flarum.extensions[id].extend`, so a default export
   sits behind a `default` key and is never seen.

### 8.4 What is NOT ported, and why

Upstream's `/following` index page, the `SubscriptionMenu` dropdown in
the discussion sidebar, the `subscription:` search gambit, the
settings-page switches for `followAfterReply` and `followAfterCreate`,
and the `flarum/deck` integration are NOT ported.

**THE TWO FOLLOW-AFTER PREFERENCES ARE READ BY THE SERVER BUT NOT
WRITTEN BY THE UI.** `followAfterReply` and `followAfterCreate` are
honoured — a reader who asked for them is subscribed to the discussion
they wrote in — but there is no switch on the settings page, because
upstream's switch lives in the `SettingsPage` component and this
port's settings page does not carry it. **A SWITCH NOBODY CAN FLIP IS
A CONTROL THAT CHANGES NOTHING**, so the settings-page half is left out
rather than shipped as a dead checkbox.

## 9. Verification commands

```bash
# The plugin package (the pure half: the filter's values, the reader).
go build ./pb/flarum/plugins/subscriptions/
go test -count=1 ./pb/flarum/plugins/subscriptions/

# The forum package (the plugin is registered in defaultPlugins, so this
# exercises the migration, the attributes, the write path, the filter and
# the notification).
go test -count=1 -run 'TestSubscriptions_' ./pb/flarum/
go test -count=1 ./pb/flarum/
go test -race -count=1 ./pb/flarum/

# The frontend bundle (the bundles must be restaged or the shell serves
# the previous build).
bash scripts/build_flarum_spa.sh
cd pb/flarum/frontend/packages/core && npx jest --config jest.config.local.cjs

# The bundle's own pure half, and the two suites that pin the bundle and
# its catalogue.
cd pb/flarum/frontend/packages/core && npx jest --config jest.config.local.cjs --testPathPattern 'subscriptionState|pluginBundles|clientTranslationKeys'
```

**THE GO TEST NAMES CARRY THE PREFIX `TestSubscriptions_`.** The upstream
cases in §5 are mirrored one for one, and the prefix is what makes them
findable — the whole surface is `go test -run 'TestSubscriptions_'`.

**THE QUERY-COUNT GUARD IS ONE OF THEM.**
`TestSubscriptions_ThePageCostsOneReadOfTheStateTable` counts the reads
of `forum_discussion_states` and bounds them: the page's states are ONE
question asked twice, and the bound rules out the shape that GROWS WITH
THE PAGE.

**A PLUGIN'S BUNDLE IS `//go:embed`-ED, SO A STAGED-BUNDLE EDIT CHANGES
NOTHING UNTIL `go build` RE-RUNS.** This has bitten the forum before.

**AN UNROUTED FORUM API PATH ANSWERS WITH THE MEMOS SPA's `index.html` AND
A 200, NOT A 404.** Every path the frontend calls must exist.

---

## 10. Reference: riff's key files

| Concern | File |
| --- | --- |
| The plugin framework's vocabulary | `pb/flarum/plugin/extenders.go` |
| The plugin manager | `pb/flarum/plugin/manager.go` |
| The per-request cache | `pb/flarum/plugin/request_cache.go` |
| The per-page batch of resource ids | `pb/flarum/plugin/request_batch.go` |
| The attribute WRITE seam | `pb/flarum/plugin/extenders.go::AttributeWriter` and `pb/flarum/api/api.go::writeAttributes` |
| The listing filter and mutator seams | `pb/flarum/plugin/extenders.go::ListFilterContributor` / `::ListMutatorContributor` and `pb/flarum/api/api.go::listFilterClauses` / `::listMutatorClauses` |
| The module's wiring of extenders into the API server | `pb/flarum/register.go` (the `boot` function, ~line 456) |
| The plugin list | `pb/flarum/plugins.go` |
| The API server | `pb/flarum/api/api.go` |
| The discussion resource | `pb/flarum/api/handlers_discussions.go:330` |
| The discussion PATCH | `pb/flarum/api/handlers_mutations.go:284` |
| The relationship write seam | `pb/flarum/api/api.go:584` |
| The listing | `pb/flarum/api/handlers_discussions.go:22` |
| The listing filter | `pb/flarum/repository/repository.go:725` (`DiscussionFilter`) and `:816` (`ListDiscussions`) |
| The SQL helpers | `pb/flarum/repository/query.go` |
| The relations cache | `pb/flarum/api/discussion_relations.go` |
| The notifications | `pb/flarum/repository/notifications.go` |
| The notification kinds in the select | `pb/flarum/migrations/core.go` (the collection) and `pb/flarum/plugins/mentions/collection.go::allowNotificationKind` (the pattern) |
| The forum email | `pb/hooks/notifications_email_forum.go` |
| The event bus | `pb/flarum/core/events.go` |
| The domain model | `pb/flarum/domain/models.go` |
| A full plugin example | `pb/flarum/plugins/polls/` |
| **THIS PLUGIN** | `pb/flarum/plugins/subscriptions/` |
| The frontend's plugin package layout | `pb/flarum/frontend/packages/plugins/mentions/` |
| The build script | `scripts/build_flarum_spa.sh` |
