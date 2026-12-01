Hi Flarum community,

I wanted to share a forum I run: **[Ravine](https://ravine.1une.cc/forum/)**.

It's a Flarum 2 forum, with Flarum's own front end — unmodified, vendored upstream — and the server side rewritten in Go. The API it talks to is Flarum's JSON:API, reimplemented in Go rather than served by PHP.

If you use Flarum, the interface should look familiar: same composer, same discussion list, same notifications, same keyboard shortcuts, same extension pages. That's the point of using the upstream front end — the client is the one you already know.

**https://ravine.1une.cc/forum/**

## Why it is written in Go

Flarum's front end is good, and its PHP backend is a perfectly reasonable way to run it. I wanted a forum I could ship as **one binary** — no PHP, no Composer, no rewrite rules, no extension updates that break on a PHP minor version, and no `composer.json` to keep in sync with the framework. Right now it's a single Go process that serves the forum, the WebSocket feed, the background queue and outbound mail.

The forum is one module of a larger project (a notes app on PocketBase), which is why it lives at `/forum/` rather than at the root.

## What actually runs

Go 1.27 + PocketBase for the data layer, the auth and the admin UI, with Centrifuge for the WebSocket feed:

- **One binary, one process.** The forum, the WebSocket feed, the background job queue and outbound mail all live in the same program.
- **SQLite by default.** Postgres and S3 are supported too, but a small community can run on one file and one container.
- **The same data model.** Discussions, posts, groups, permissions, tags, notifications and preferences keep Flarum's names and meanings, because the front end reads them by name.

## The extension set

The first-party extensions are ported, keeping upstream's namespaces and upstream's permission keys:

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

A few details that took some care to get right, because the front end is upstream's and expects upstream's behaviour:

- **Realtime is a WebSocket, not a poll.** A page subscribes to a channel over one socket and the server pushes an event when something it is looking at changes. Live posts, a live discussion list, live notifications, and a "N viewing" count on the discussion hero — all pushed, never polled.
- **Polls can be created from the composer**, and the poll travels with the post in one transaction. An invalid payload rolls the post back rather than leaving a post without its poll.
- **Restricted tags restrict.** A tag's own permission grant answers for the discussion, so a restricted tag doesn't fall back to the global grant.
- **The tag tree is drag-to-reorder** in the admin, with primary and secondary tags and a per-tag default sort.
- **The leaderboard is computed** by metric and period, with the ranks as first-class resources.

## Where it falls short

Better to be precise than generous, since a showcase is a thing people can go and look at:

- **PHP extensions do not run here.** Each one needs a port. The list above is the list.
- **`flarum/subscriptions` is the one first-party extension still missing** — everything else in that table is here.
- **There is no server-side rendering.** The page you load is a boot shell, so a link preview shows the forum rather than the discussion. The sitemap is what makes the content findable.
- **The vendored front end is roughly two years behind `2.x`** — the snapshot is recorded with its blob hashes in the repository, so you can see exactly what it is. Things upstream has added since then are not implemented.
- **The admin panel is partial.** The settings, permissions, groups, mail, statistics, sitemap, tags and ranks work; some upstream admin screens do not exist.

## Try it

The forum is live and open. There are three threads in it right now, all welcome posts — the English one has the full feature matrix in it.

- The welcome post, in [English](https://ravine.1une.cc/forum/d/hkr80guepr3d5c5-welcome-this-forum-is-a-go-port-of-flarum), [简体中文](https://ravine.1une.cc/forum/d/sd231drtpjfhs4c-flarum-go) and [Français](https://ravine.1une.cc/forum/d/u8kqksggq0go6se-bienvenue-ce-forum-est-un-portage-go-de-flarum).
- Sign in with a personal access token or a PocketBase account if you want to try posting, reacting, or voting in a poll.

The source is open: **[github.com/incurl/riff](https://github.com/incurl/riff)** (MIT).

## Questions

Mostly about the hard parts, which I'd expect others here to have opinions on:

- **Has anyone written a Flarum extension that would be worth porting?** The extension framework exists — the plugin system has asset bundles, attribute contributors, notification kinds, relationship writers, permission handlers and cron tasks — but the ports so far are the first-party ones. A third-party extension that many people use would tell me more about the framework than another first-party one would.
- **How do you handle the front end moving under you?** The vendored snapshot is the hardest part of this project. Flarum's `2.x` branch is active, and a port that tracks it needs a strategy for absorbing upstream's changes to a front end that is two years behind.
- **Is a Go port of Flarum interesting to anyone else, or is this a dead end?** If it's a dead end, I'd rather know now than in another year.

Happy to answer questions about the implementation, the JSON:API contract, or how the front end is driven without a PHP runtime behind it.

Thanks to the Flarum team for the front end — it's what made this possible.

