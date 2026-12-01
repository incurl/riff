Hi Flarum community,

I'd like to show you something unusual: a Flarum forum that isn't running on PHP.

**[Ravine](https://ravine.1une.cc/forum/)** is a Flarum 2 forum whose entire server has been rewritten in Go. The front end is Flarum's own — unmodified, vendored upstream — and the API it talks to is Flarum's JSON:API, reimplemented in Go rather than served by PHP.

If you use Flarum, you should recognise it immediately: same composer, same discussion list, same notifications, same keyboard shortcuts, same extension pages. The front end cannot tell the difference, because there is no difference to tell.

**https://ravine.1une.cc/forum/**

## Why I did it

Flarum's front end is excellent, and its PHP backend is a perfectly reasonable way to run it. But I wanted a forum I could ship as **one static binary** — no PHP, no Composer, no nginx rewrite rules, no extension updates that break on a PHP minor version, and no `composer.json` to keep in sync with the framework. The result is a single Go process that serves the forum, the WebSocket feed, the background queue and outbound mail.

The forum is one module of a larger project (a notes/memos app on PocketBase), which is why it lives at `/forum/` rather than at the root.

## What actually runs

The stack is **Go 1.27 + PocketBase** (for the data layer, the auth and the admin UI) with **Centrifuge** for the WebSocket feed:

- **One binary, one process.** The forum, its WebSocket feed, the background job queue and outbound mail all live in the same program.
- **SQLite by default.** Postgres and S3 are supported, but a small community can run on one file and one container.
- **The same data model.** Discussions, posts, groups, permissions, tags, notifications and preferences keep Flarum's names and meanings, because the front end reads them by name.

## The extension set

The first-party extensions are ported, with upstream's namespaces and upstream's permission keys:

| Extension | Upstream |
| --- | --- |
| Tags | `flarum/tags` |
| Likes | `flarum/likes` |
| Mentions | `flarum/mentions` |
| Lock | `flarum/lock` |
| Sticky | `flarum/sticky` |
| Suspend | `flarum/suspend` |
| Markdown | `flarum/markdown` |
| Attachments | `fof/upload` |
| Polls | `fof/polls` |
| Gamification | `fof/gamification` |
| Statistics | `fof/statistics` |
| Sitemap | `fof/sitemap` |

Two language packs ship too: **Simplified Chinese** (`zh-Hans`) and **French** (`fr`).

A few details that took some care to get right, because the front end is upstream's and expects upstream's exact behaviour:

- **Realtime is a WebSocket, not a poll.** A page subscribes to a channel over one socket and the server pushes a typed event when something it is looking at changes. Live posts, a live discussion list, live notifications, and a "N viewing" presence count on the discussion hero — all pushed, never polled.
- **Polls can be created from the composer**, and the poll travels with the post in one transaction. An invalid payload rolls the post back rather than answering 201 for a post without its poll.
- **Restricted tags really restrict.** A tag's own permission grant answers for the discussion, so a restricted tag doesn't inherit the global grant.
- **The tag tree is drag-to-reorder** in the admin, with primary and secondary tags and a per-tag default sort.
- **The leaderboard is computed** by metric and period, with the ranks as first-class resources.

## Where it falls short

I'd rather be precise than generous, because the point of a showcase is that people can look at it:

- **PHP extensions do not run here.** Each one needs a port. The list above is the list.
- **`flarum/subscriptions` is the one first-party extension still missing** — everything else in that table is here.
- **There is no server-side rendering.** The page you load is a boot shell, so a link preview shows the forum rather than the discussion. The sitemap is what makes the content findable.
- **The vendored front end is roughly two years behind `2.x`** — the snapshot is recorded with its blob hashes in the repository, so you can see exactly what it is. Features upstream has added since then are not implemented.
- **The admin panel is partial.** The settings, permissions, groups, mail, statistics, sitemap, tags and ranks all work; some upstream admin screens do not exist.

## Try it

The forum is live and open, and there are three threads in it right now — the welcome post is the interesting one to read, because it has the full feature matrix in it.

- The welcome post, in [English](https://ravine.1une.cc/forum/d/hkr80guepr3d5c5-welcome-this-forum-is-a-go-port-of-flarum), [简体中文](https://ravine.1une.cc/forum/d/sd231drtpjfhs4c-flarum-go) and [Français](https://ravine.1une.cc/forum/d/u8kqksggq0go6se-bienvenue-ce-forum-est-un-portage-go-de-flarum).
- Sign in with a personal access token or a PocketBase account if you want to try posting, reacting, or voting in a poll.

The source is open: **[github.com/incurl/riff](https://github.com/incurl/riff)** (MIT).

## What I'd genuinely like to hear

This is the part I'm most interested in, because the interesting problems are the ones Flarum's own users have already run into:

- **Has anyone here written a Flarum extension that would be worth porting?** The extension framework exists — the plugin system has asset bundles, attribute contributors, notification kinds, relationship writers, permission handlers and cron tasks — but the ports so far are first-party ones. A third-party extension that many people use would tell me much more about the framework than another first-party one would.
- **How do you handle the front end moving under you?** The vendored snapshot is the hard part of this project. Flarum's `2.x` branch is active, and a port that tracks it needs a strategy for absorbing upstream's changes to a front end that is two years behind.
- **Is a Go port of Flarum interesting to anyone else, or is this a dead end?** If it is a dead end, I would rather know now than after another year.

Happy to answer questions about the implementation, the JSON:API contract, or how the front end is driven without a PHP runtime behind it.

Thanks to the Flarum team for the front end — it's the reason this was possible at all.

