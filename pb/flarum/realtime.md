# The forum's realtime feed

**Status: implemented — this document is the reference for it.** The forum has
no polling: a page subscribes to a channel over one WebSocket and the server
pushes a typed event when something it is looking at changes. This document
covers the transport, the credential resolution, the channel and event
contracts, the browser client, what each page does with an event, and the
failure modes that are easy to mistake for "the websocket is broken".

The one-line summary lives in AGENTS.md's realtime row; the code is:

| File | Owns |
| --- | --- |
| [`pb/flarum/realtime.go`](realtime.go) | The node and its lifecycle, the channel names, the `{"type","data"}` envelope, `publish`, `DisconnectUser`, the presence blob. |
| [`pb/flarum/realtime_auth.go`](realtime_auth.go) | The per-connection subscribe handler, the channel ACL, the actor projection. |
| [`pb/flarum/realtime_hooks.go`](realtime_hooks.go) | The collection-level publication hooks and every payload they publish. |
| [`pb/flarum/realtime_test.go`](realtime_test.go) | The protocol, driven over a real WebSocket (`golang.org/x/net/websocket`). |
| [`pb/flarum/frontend/packages/core/src/forum/utils/realtimeClient.ts`](frontend/packages/core/src/forum/utils/realtimeClient.ts) | The browser client (and its Jest suite beside it). |
| [`ForumApplication.tsx`](frontend/packages/core/src/forum/ForumApplication.tsx), [`IndexPage.tsx`](frontend/packages/core/src/forum/components/IndexPage.tsx), [`DiscussionPage.tsx`](frontend/packages/core/src/forum/components/DiscussionPage.tsx), [`ViewersBadge.tsx`](frontend/packages/core/src/forum/components/ViewersBadge.tsx) | The consumers: the lazy client and the notification badge, the list, the discussion, the presence badge. |

## Why a transport, and not polling

The feed replaced `liveRefresh.ts`, which revalidated the open page every 30
seconds while the tab was visible (and once more when it came back). That module
was deliberately careful — it revalidated rather than refetched, so scroll
position, the open page and the reader's filters survived — and the realtime feed
keeps that discipline (`revalidate()` on the list, `catchUp()` on the
discussion). What it could not fix is inherent to asking on a timer:

- **The answer was only as fresh as the last tick.** A reply could sit invisible
  for up to 30 seconds, and "how stale is my page" was not a question anyone
  could answer from the UI.
- **The cost was unconditional.** Every visible page re-read its data every 30
  seconds whether or not anything had changed, and a forum with several tabs
  open paid for each of them.
- **One thing could not be polled at all.** The unread badge is a CLIENT-side
  counter (`user.newNotificationCount()`) that opening the notification list
  zeroes; re-reading the user record would resurrect a badge the reader had
  already cleared. It has to be pushed.

So: one WebSocket per tab, one node per process, and events that carry enough
identity for a page to revalidate *precisely* instead of reloading.

## One node, in memory

`newRealtimeHub` builds a single `centrifuge.Node` (github.com/centrifugal/centrifuge
v0.40.1) with Centrifuge's in-memory engine. There is no standalone Centrifugo
service and no Redis, so one riff binary is the whole realtime stack.

```go
centrifuge.New(centrifuge.Config{
    Version:  CoreVersion,                  // what the client sees in the connect reply
    Name:     "riff-forum",
    LogLevel: centrifuge.LogLevelError,     // → the module's slog logger
})
```

Two consequences follow from "in memory", and both matter operationally:

- **The broker is per process.** Two riff instances behind a load balancer do
  not share publications — each would deliver only to the tabs connected to it.
  The deployment is a single machine (see `fly.toml`), which is why this is
  enough; a second instance would need Centrifuge's Redis engine.
- **A publication is a memory-broker write, not a network call.** That is what
  makes it safe to publish synchronously from a record hook (below).

On the proxy side nothing special is needed: caddy's `reverse_proxy` forwards
the `Upgrade`/`Connection` headers, so the existing `/forum/*` handler carries
the WebSocket as it is. What the proxy must *not* do is strip `/forum` — the
handshake URL is built from the same base path as every other forum URL — which
is the same rule the JSON:API already follows.

## The lifecycle

| When | What |
| --- | --- |
| `newModule` (during `OnServe`) | `newRealtimeHub` builds the node, binds `OnConnecting` and `OnConnect`, and creates the WebSocket handler. Nothing is running yet. |
| `Module.mount` (same `OnServe`) | `start()`: registers the publication hooks, then `go node.Run()`. |
| `OnBootstrapClear` **and** `OnTerminate` | `stop()`: `node.Shutdown` with a 5 s drain, guarded by a `sync.Once`. |

Both teardown hooks are bound on purpose: a test triggers `OnBootstrapClear`
and never `OnTerminate`, so binding only the latter would leave the node's
goroutines running after the app is gone (the same rule the rest of the
module's detached work follows). The `sync.Once` is what makes the second call
a no-op rather than a second shutdown.

The drain is a courtesy to the browser: a clean close lets the client's own
reconnect logic run, instead of the tab waiting out a socket read timeout.

The WebSocket handler is built with `Compression: false`. The payloads are small
JSON objects and permessage-deflate costs more than it saves at that size.

## The endpoint, and who the caller is

```
GET /forum/realtime/websocket          (WSS on an https page)
```

One literal `GET` route, mounted beside the SPA catch-all. It has to be a route
of its own: the module's catch-all (`GET /forum/{path...}`) would otherwise
answer the handshake with the SPA shell and a **200**, which a WebSocket client
reports as "not a websocket" with nothing else to go on. `GET` (not `Any`)
because PocketBase bakes the method into the route pattern.

The client builds the URL from the forum document's `basePath` and the page's
own protocol, so a sub-path mount and a TLS-terminating proxy both work without
configuration: `wss://host/forum/realtime/websocket` on https,
`ws://…` on http.

### Credentials

A browser cannot set an `Authorization` header on a WebSocket handshake, so the
caller is resolved from the HTTP request exactly as every other forum surface
resolves it (`session.Resolver.ResolveRequest`), in this order:

| # | Spelling | Used by |
| --- | --- | --- |
| 1 | The `e.Auth` a middleware already set | not used here (`ServeHTTP` passes `nil`) |
| 2 | `Authorization: Bearer` — a PocketBase auth token, then a `memos_pat_*` PAT | scripts, tests, non-browser clients |
| 3 | `?access_token=` — a PocketBase auth token, then a PAT | a browser under a front-end that cannot carry the cookie |
| 4 | The `forum_access_token` cookie | the forum's own SPA, which needs nothing at all |

The query spelling (3) is checked **after** the header and **before** the
cookie, so a request that presents a bearer token is never downgraded by a stale
query parameter. It is the one spelling a browser can always produce on a
handshake, which is why the tests and the MCP-style clients use it.

The resolved record becomes Centrifuge credentials on the request context:

```go
ctx := centrifuge.SetCredentials(r.Context(), &centrifuge.Credentials{
    UserID: record.Id,                 // "" for a guest
    Info:   realtimeClientInfo(...),   // the presence blob, see below
})
```

`OnConnecting` then returns an **empty** reply on purpose. Returning credentials
there would duplicate the resolution above and could disagree with it — and an
empty `UserID` there would shadow the context value and disconnect everybody.

**A guest is a valid connection.** The forum is readable by guests, so a guest
may subscribe to the public channels; the subscribe check is what keeps them
out of the private ones. An anonymous connection carries `UserID: ""` and an
empty presence blob.

### Origin

`centrifuge.WebsocketConfig.CheckOrigin` is left nil, which makes the library
apply its **same-host** check: when a request carries an `Origin`, its host must
equal the request's `Host` (an absent `Origin` — a non-browser client — passes).
A browser page served from another origin therefore cannot open the socket, and
there is no CORS-style knob to allow it. Embedding the forum's live feed in a
third-party page is out of scope rather than misconfigured.

### Keep-alive

The node pings every 25 s (the library default) and the client answers each ping
with an empty JSON object, which is the protocol's pong. A dead tab is dropped
after the pong timeout (10 s) — which is also when its presence entry stops
being refreshed.

## The protocol

The client speaks Centrifuge's JSON protocol over a plain WebSocket: **one JSON
object per line**, a numeric `id` on every command, a reply carrying that `id`,
and pushes that are not replies.

| Direction | Frame | Notes |
| --- | --- | --- |
| → | `{"id":1,"connect":{}}` | the handshake command, sent on `open`; the credentials travelled with the HTTP upgrade |
| ← | `{"id":1,"connect":{…}}` | carries the node's version (`CoreVersion`) |
| → | `{"id":2,"subscribe":{"channel":"discussion:abc","join_leave":true,"recover":true}}` | plus `epoch`/`offset` when resuming |
| ← | `{"id":2,"subscribe":{"epoch":…,"offset":…,"publications":[…]}}` | the recovered publications, oldest first |
| → | `{"id":3,"unsubscribe":{"channel":"…"}}` | sent when the last handler lets go |
| ← | `{}` | a server ping |
| → | `{}` | the pong |
| ← | `{"push":{"channel":…,"pub":{"offset":…,"data":{…}}}}` | one publication |
| ← | `{"push":{"channel":…,"join"/"leave":{"info":{…}}}}` | presence |
| ← | `{"id":2,"error":{"code":103,"message":"permission denied"}}` | the subscribe refusal |

Inside `pub.data` sits **riff's envelope**, which is the part a page reads:

```json
{ "type": "post.created", "data": { "discussionId": "…", "postId": "…", "number": 7 } }
```

The envelope is always `{"type", "data"}`; the client unwraps it and hands the
page `{type, data}`. A `type` is a public contract — renaming one silently stops
every client from reacting, with no error anywhere.

## The channels

Four shapes, and a **closed namespace**: anything else is refused, so a client
cannot invent a channel name and read another namespace by accident.

| Channel | Who may subscribe | Carries |
| --- | --- | --- |
| `forum` | anyone who may `viewForum` | every change that adds, reorders or removes a row of the discussion list |
| `discussion:{id}` | anyone who may `viewForum`, plus: the discussion must exist; a hidden discussion needs `hideDiscussion` | that discussion's posts, plus its own renames and locks |
| `user:{id}` | **only that account** — a moderator may not read somebody else's | `notification.created`, and `post.liked`/`post.unliked` on the account's own posts |
| `global:announcement` | anyone who may `viewForum` | nothing publishes on it today; it is a stable name an announcement plugin (or a queued broadcast) can use |

Three rules make the ACL what it is:

- **The subscribe handler is per connection, and that is not optional.**
  `centrifuge.SubscribeEvent` carries the channel, not the identity, so only the
  closure installed in `OnConnect` (where `client.UserID()` is known) can answer
  "may *this* reader watch this discussion". A node-wide `OnSubscribe` cannot —
  and pretending otherwise is how a private channel ends up public.
- **The actor is resolved once, at handshake time.** Every subscription a
  connection makes asks about the same account; re-reading it per channel would
  be one query per subscription for an answer that cannot change without a
  reconnect. The projection mirrors the API server's, including the suspension
  rule: a suspended account maps to the guest group, so the socket cannot grant
  a permission the page would refuse.
- **A refusal is an error, not silence.** `ErrorPermissionDenied` (code 103)
  makes the client's subscription fail visibly; a silent no-op would look exactly
  like a broken WebSocket.

The hidden-discussion rule is the one with a leak behind it: the discussion page
refuses to render a hidden discussion to a reader without `hideDiscussion`, so
the socket has to refuse the channel too — otherwise the page would be empty
while its posts streamed in.

## The events

| `type` | Published on | `data` | Published when |
| --- | --- | --- | --- |
| `post.created` | `discussion:{id}` + `forum` | `discussionId`, `postId`, `number`, `userId`, `postType` | a `forum_posts` row is created — a reply, an import, **or an event post** (`discussionRenamed`, `discussionTagged`) |
| `post.updated` | `discussion:{id}` + `forum` | same | a post is edited or hidden |
| `post.deleted` | `discussion:{id}` + `forum` | same | a post is deleted |
| `discussion.created` | `forum` + `discussion:{id}` | `discussionId`, `title`, `slug`, `userId`, `state` | a discussion is started |
| `discussion.updated` | `forum` + `discussion:{id}` | same | renamed, locked, stickied, hidden, re-tagged — **and every reply**, because a reply bumps `last_posted_at` and `comment_count` |
| `discussion.deleted` | `forum` + `discussion:{id}` | same | a discussion is deleted |
| `post.liked` | `discussion:{id}` + `user:{postAuthorId}` | `postId`, `discussionId`, `userId` (the liker), `postAuthorId` | a `forum_likes` row is created |
| `post.unliked` | `discussion:{id}` + `user:{postAuthorId}` | same | a like row is deleted |
| `notification.created` | `user:{id}` | the notification's **JSON:API document** — `data` (the resource) and `included` (the records its relationships point at) | a `forum_notifications` row is created |

Two consequences worth knowing before debugging:

- **A reply publishes two events** (`post.created` *and* `discussion.updated`),
  because the discussion row really did change. The pages are written to
  tolerate that: revalidation is idempotent, so the second event costs a
  redundant refresh and nothing else.
- **`postType` is why an event post can be told apart** from a comment. The
  discussion page does not branch on it (it re-reads the stream either way), but
  the field is there for a client that wants to.

### The notification is a RESOURCE, not a summary

Every other event carries a small summary — the ids the page needs to fetch
what changed. The notification is different: it carries the notification's
**JSON:API document**, and the client pushes it into the store with
`app.store.pushPayload(data)`.

That is upstream's `flarum/realtime` contract, and it is what makes the inbox
live: the resource lands in the store, so the row renders without a refetch.
The summary form (`{id, kind, user}`) is **not** consumable by
`pushPayload` — it wants a document with `data`, and the records the
relationships point at under `included`. So a summary can only bump the badge
counter, and the inbox stays stale until the reader reloads the page.

The `included` half is not optional. The frontend resolves a relationship
through the store (`Model.hasOne` is `store.getById(type, id)`), so a
relationship whose target never arrived reads as **absent** — and a
notification whose `fromUser` is missing renders a **blank row**. The
notification therefore carries its author and its recipient.

The document is built by `api.NotificationDocument`, from the SAME projection
the API serves — so a notification that arrives over the socket is shaped
exactly like one that was fetched.

**THE HOOK IS BOUND TO `forum_notifications`, NOT `notifications`.** The host
owns a `notifications` collection too — the memos side's inbox, whose `type`
field allows only `SPACE_INVITATION`, `MEMO_COMMENT` and `MEMO_MENTION`. The
forum's inbox is `forum_notifications`, and that is what the repository writes
to and what carries the forum's kinds (`postLiked`, `commentOnPost`,
`userMentioned`, …). A hook bound to the host's collection is a hook that
never runs: the badge stayed frozen until the page was reloaded.

## Where publications come from

Every write is announced by a **collection-level after-success hook**, never by
the handler that performed it:

```go
app.OnRecordAfterCreateSuccess("forum_posts").BindFunc(…publishPost(EventPostCreated)…)
app.OnRecordAfterCreateSuccess("forum_likes").BindFunc(…publishLike(EventPostLiked)…)
app.OnRecordAfterCreateSuccess("forum_notifications").BindFunc(…publish(ChannelUser(id), …)…)
```

This is deliberate. A post is created by the core's reply handler, by the import
path, by a plugin and by a test's direct `app.Save`; a publish call in each of
those sites would eventually miss one — which is exactly how a forum ends up
with a live feed that works for replies but not for edits.

The hooks are **after-success**, so a write that fails validation announces
nothing, and they publish **synchronously**:

- the record event is shared with the framework and must not be read from
  another goroutine (see AGENTS.md's detached-worker note);
- publishing is a memory-broker write, not a network call, so it costs the
  request almost nothing.

## Presence: who is reading this

Presence is **pushed, not asked for**. The subscribe handler answers with:

```go
SubscribeOptions{
    EmitPresence:  true,          // register this client in the channel's presence set
    EmitJoinLeave: true,          // broadcast its join
    PushJoinLeave: e.JoinLeave,   // ...to this reader only if it asked (join_leave: true)
    EnableRecovery:    e.Recoverable,
    EnablePositioning: e.Positioned || e.Recoverable,
}
```

The client always asks (`join_leave: true`), so it receives a `join` push for
each reader that arrives after it and a `leave` push for each one that goes.
Each push carries `conn_info`, the blob built at handshake time:

```json
{ "id": "…", "username": "alice", "avatar": "/forum/avatars/…" }
```

Only public fields — the avatar is a *path*, because the client already knows
the mount prefix. `ViewersBadge` renders "N viewing" from
`app.realtime.viewers(channel)` with **no request at all**, and puts the names in
the element's `title`, so they are one hover away. A guest is counted but not
named, because a guest has no username.

Three limits are worth stating, because they decide what the badge means:

- **The reader counts the OTHERS, not themselves.** The join broadcast reaches
  the channel's other subscribers, not the client that just subscribed, so
  `viewers` never contains the reader's own connection and "2 viewing" next to
  a discussion of three people means two other people.
- **A reader who arrives second does not learn who is already there.** The
  server does not replay the current viewers on subscribe, so a page that opens
  onto a discussion somebody is already reading shows no badge until the next
  join or leave. Making it exact would mean a presence command (and an
  authorization handler for it) for a count that is decoration.
- **Presence is emitted on every subscribed channel** (the options are not
  conditional), so the `forum` and `user:{id}` channels have presence sets too.
  Nothing renders them; only the discussion page does.

A connection that dies without a clean leave stops refreshing its presence,
which the library does every 25 s, so the count can over-report for a few
seconds on top of the above. That is why nothing but the badge reads it.

## Recovery, reconnect, and what happens after a long gap

Every publication is written with a history window:

```go
node.Publish(channel, payload, centrifuge.WithHistory(25, time.Minute))
```

25 publications or one minute, per channel. That is what makes a reconnect a
**recovery** rather than a reload: the client remembers the `epoch` and `offset`
it reached per channel, and resubscribes with them, so the node replays what it
missed. The recovered publications arrive in the subscribe *reply*, oldest
first, and the client dispatches them before any live push.

The client's reconnection behaviour:

| Situation | What happens |
| --- | --- |
| The socket closes for any reason | Reconnect with a backoff of 1 s, 2 s, 4 s … capped at 30 s. |
| The tab becomes visible again | Reconnect immediately, skipping the backoff — a reader returning to a backgrounded tab is exactly who is looking at stale content. |
| The gap is within the history window | The missed events are replayed; the page reacts as if it had been connected. |
| The gap is longer than the window | The server answers the resubscribe with `unrecoverable position`; the client keeps the page as it is (see **Known gaps** below). Every handler revalidates rather than patching state, so the page heals on its next event or navigation. |
| A subscription is refused | Not retried by the client: the page's next mount asks again, and the answer may legitimately change once the reader signs in. |

A missed event inside the window is therefore self-healing rather than a
permanently stale page, which is why no page keeps a "last seen" cursor of its
own.

**Known gaps.** Two are deliberate, one is not, and all three are worth knowing
before reporting "the feed went quiet" as a bug:

- **A gap longer than the history window is not recovered, and not detected.**
  The resubscribe is refused with `unrecoverable position`; the client marks the
  channel not-live, does not retry, and keeps the stale `epoch`/`offset` — so
  that page receives nothing further until it unmounts (navigating away and back
  drops the channel and its position) or the tab reloads. The events already
  missed cannot be replayed either way; what is missing is the automatic
  revalidation the page would need. The handlers are written so that the next
  event or navigation revalidates, but a page that reaches this state and is
  left open stays stale — the fix is in the client, not the server.
- **A broadcast is only within this process.** Nothing crosses instances.
- **Presence is approximate** in the two ways listed under
  [Presence](#presence-who-is-reading-this).

## What each page does with an event

| Where | Subscribes to | On an event |
| --- | --- | --- |
| `ForumApplication` | `user:{id}` of the signed-in account | `notification.created` → **pushes the resource into the store** (`app.store.pushPayload`), **prepends it to the notification list**, increments `newNotificationCount` and redraws. The badge is a client-side counter that opening the list zeroes, so a refetch could never have done this — and the list has to be told separately, because `NotificationList` renders the paginated state's OWN pages, not the store. |
| `IndexPage` | `forum` | `discussion.created/updated/deleted` and `post.created` → `app.discussions.revalidate()`, which re-requests page 1 **without clearing first** — the list stays rendered, and the reader keeps their scroll position and the active filter (a `clear()` would blank it behind a spinner for a request they never made). |
| `DiscussionPage` | `discussion:{id}` | `post.created`/`post.deleted` → `catchUp()`; `post.updated` → re-read the discussion, then `catchUp()`; `discussion.updated` → re-read the discussion (the hero and the controls read the model). |
| `ViewersBadge` | — (renders presence) | Re-renders from `app.realtime.viewers(channel)`. |

`revalidate()` has one wrinkle that is easy to reintroduce: the list also holds
`extraDiscussions` (rows realtime prepended), and `revalidate()` deliberately
does not clear them — so it drops only the ids the new page actually contains.
Left alone, a discussion would render from both places, which a reader coming
back to an idle tab sees as a duplicate row.

`catchUp()` is the careful half:

1. capture `stream.viewingEnd()` **first** — whether the reader is at the end of
   the stream, before anything changes;
2. re-read the discussion from the API;
3. if (and only if) the reader *was* at the end, `stream.syncEnd()`, which
   fetches the missing posts **by id** rather than the whole page.

A reader scrolled up in a long discussion is therefore never moved: their window,
their scroll position and their place stay exactly where they were, and the new
posts are one "jump to last" away. A failed refresh is swallowed — what is
already on screen remains the best answer available.

Neither page trusts the payload as a replacement for its own state. The event
carries ids, not models: the page revalidates, so the event is a hint that
something changed, never the change itself.

### Subscriptions follow the page's lifetime

`DiscussionPage` reconciles its subscription in `oncreate` **and** `onupdate`,
because the discussion arrives asynchronously and changes when the reader
navigates from one discussion to the next:

```ts
protected syncRealtime() {
  const discussion = this.discussion;
  if (!discussion) return;
  const id = discussion.id();
  if (!id) return;
  const channel = discussionChannel(id);
  if (channel === this.subscribedChannel) return;   // already on it
  this.unregisterRealtime?.();                      // drop the old channel
  this.unregisterPresence?.();
  this.subscribedChannel = channel;
  …
}
```

and releases both in `onremove`. A page that skipped either half would hold a
channel for a discussion the reader has left — private events for a page they
are no longer on, and a presence entry that keeps saying they are reading it.

### Logout ends the stream

`logoutHandler` calls `DisconnectUser(actor.ID())` before clearing the cookie.
Without it a signed-out browser keeps receiving the account's private events
until its socket happens to drop.

## The browser client

`RealtimeClient` is written in the vendored frontend rather than installed from
npm: the frontend must not grow a dependency for one file, and the protocol this
client needs is small. Its whole public surface is five methods:

| Method | Purpose |
| --- | --- |
| `subscribe(channel, handler)` → unsubscribe | One channel's events. Subscribing twice to the same channel is **one** subscribe request and two handlers. |
| `onPresence(channel, handler)` → unsubscribe | Called immediately with the current viewers, then on every join/leave. |
| `viewers(channel)` | The current viewers, for a component that renders on redraw (the badge). |
| `connect()` | Idempotent; called by `subscribe`, so a page never coordinates with boot. |
| `close()` | Stops reconnecting and unregisters the visibility and page-show listeners. |

It is created lazily on `ForumApplication` (`app.realtime`), because the URL
depends on the forum document's `basePath`, which is only known after the boot
payload is read.

Behaviour that is easy to get wrong a second time:

- **A channel is dropped when its last handler lets go**, and only then is an
  `unsubscribe` sent. A page that unmounts cannot leave a channel subscribed.
- **Handlers are isolated**: one page's throwing handler must not cost the
  others their event, so each dispatch is wrapped.
- **Presence state lives per channel** and is keyed by connection id, so two
  tabs of the same account count as two viewers (they are two connections).
- **`{type, data}` is unwrapped here**, not in the pages: a publication that
  does not carry a string `type` is dropped, so a page's switch never sees a
  malformed event.
- **A page restored from the BACK/FORWARD CACHE reconnects.** The browser fires
  no `visibilitychange` for a bfcache restore, and the page's own state
  still says "connected" — the socket died while the page was in the cache
  and nothing said so. So the client listens for `pageshow` with `persisted`
  set and forces a reconnect. The reconnect marks the channels not-live
  FIRST, so the new socket subscribes them again (otherwise the subscribe is
  skipped and the page is connected to a socket it is subscribed to nothing
  on), and each channel re-sends its recovery position — which is what makes
  the server replay what was missed. Upstream's `flarum/realtime` does the
  same thing.

## What it deliberately does not do

- **No Redis and no standalone Centrifugo.** One in-process node; a second
  instance would need Centrifuge's Redis engine, and the deployment is a single
  machine.
- **No per-tag or per-category channels.** The tag page is a filtered view of
  the same discussion list, so it subscribes to `forum` and revalidates with its
  own filter.
- **No typing indicators, no read receipts, no "someone is composing".** Each
  would be a publication per keystroke for a feature the forum does not have.
- **No client-side presence command.** Viewers come from join/leave pushes, so
  there is nothing to ask for — and the cost of that is stated under
  [Presence](#presence-who-is-reading-this): a reader who arrives second sees no
  badge until the next join or leave.
- **No polling fallback.** A browser without WebSocket support gets a forum that
  does not live-update; it still works, because every page loads its data over
  the JSON:API.
- **Nothing through the queue or the webhooks.** A publication is ephemeral by
  design: it is a hint to revalidate, so it does not need durability, retries or
  an outbox.

## Failure modes, and what each looks like

| Symptom | Cause |
| --- | --- |
| The handshake answers **200 with HTML** ("not a websocket") | The route is not mounted at the URL being dialled — usually a proxy that strips `/forum`, or a base path mismatch. The SPA catch-all answered instead. |
| The socket opens, then closes (and reconnects in a loop) | The upgrade was rejected: the origin check refused it (a cross-origin page), or nothing forwards the `Upgrade` header to riff (a proxy that terminates HTTP without upgrading). |
| A subscription fails with `permission denied` | Working as designed: `user:{otherId}`, a hidden discussion, or a signed-out reader. |
| The page is live for replies but stale for edits | A publication hook is missing for that collection, or the page's `switch` does not handle the type. |
| "N viewing" is 0 next to a discussion somebody is reading | Expected on arrival: the server does not replay the viewers already present (see Presence). The count starts at the next join or leave. |
| "N viewing" never appears at all | `EmitPresence`/`EmitJoinLeave` dropped, `join_leave` not sent, or the badge is reading a different channel id than the page subscribed to. |
| A signed-out tab keeps receiving notifications | `DisconnectUser` is not called on logout. |
| Everything reconnects every 25 s | The client is not answering the ping (it must reply `{}` to an empty object). |
| A burst of reconnects across many tabs | Expected after a server restart; the backoff caps at 30 s and recovery covers the gap. |
| A page stops updating after a laptop wakes from a long sleep | `unrecoverable position`: the reconnect came back after the channel's one-minute history window, and the client does not resubscribe from scratch. Documented gap — navigating away and back (or reloading) resubscribes cleanly. |

## Verification

```bash
# The protocol, over a real WebSocket: connect, subscribe, publish, the hidden-
# discussion refusal, the personal channel, likes reaching the author, presence.
go test -count=1 -run 'TestRealtime_' ./pb/flarum/

# The client: handshake, dispatch, ping, presence, recovery after a reconnect.
cd pb/flarum/frontend/packages/core && npx jest --config jest.config.local.cjs --testPathPattern 'realtimeClient'
```

After changing a page's handler or the client, the bundles must be restaged
(`bash scripts/build_flarum_spa.sh`) — the Go binary embeds `ui/dist`, and the
shell keeps serving the previous build until it is rebuilt.

## Adding a new event

1. Add the `Event*` constant and decide the payload in
   [`realtime.go`](realtime.go) — the payload carries **ids**, not models.
2. Publish it from the **collection hook** in
   [`realtime_hooks.go`](realtime_hooks.go), not from a handler.
3. Handle it in the page that should react
   ([`IndexPage.tsx`](frontend/packages/core/src/forum/components/IndexPage.tsx)
   or [`DiscussionPage.tsx`](frontend/packages/core/src/forum/components/DiscussionPage.tsx)),
   and prefer revalidating over mutating local state.
4. Pin it in `realtime_test.go` (the Go suite drives the real protocol) and, if
   the page's reaction is non-trivial, in the Jest suite.
5. Record the contract here and in AGENTS.md's realtime row.
