# Welcome — this forum is a Go port of Flarum

Hello, and welcome to the first post.

If you have used a Flarum forum before, this will feel familiar: the same
layout, the same composer, the same notifications, the same keyboard
shortcuts. That is on purpose — the front end here **is** Flarum's.

What is different is everything behind it.

## What "a Go port" actually means

Flarum is a PHP application. This forum keeps Flarum's client and rewrites
its server from scratch in Go, reimplementing Flarum 2.x's JSON:API
contract — the same URLs, the same resource shapes, the same relationship
and `included` semantics — so the unmodified front end cannot tell the
difference.

The result:

- **One binary.** No PHP, no Composer, no rewrite rules, no extension
  updates that break on a PHP minor version.
- **One process.** HTTP, WebSockets, the background queue and outbound mail
  all live in the same program.
- **SQLite by default.** Postgres and S3 are supported, but a small
  community can run on a single file and a single container.
- **The same data model.** Discussions, posts, groups, permissions, tags,
  notifications and preferences keep Flarum's names and meanings, because
  the front end reads them by name.

The trade-off is honest and worth stating up front: this is a
reimplementation, not a compatibility layer. Extensions written in PHP do
not run here. A Flarum extension only arrives when someone ports it, so the
catalogue below is the catalogue — and the gaps are real, named, and listed.

## How to read the completeness bars

The bars measure **how much of the upstream extension's user-facing surface
is here**, not lines of code. Every missing piece is named in the notes, and
"missing" means missing on purpose rather than broken.

| Bar | Meaning |
| --- | --- |
| ●●●●● | Complete — the upstream surface is here |
| ●●●●○ | Near — the main things work; a named extra is absent |
| ●●●○○ | Partial — the core works, real surfaces are absent |
| ●●○○○ | Early — a slice, not the whole |
| ○○○○○ | Not ported |

## The core forum

| Feature | Coverage | Notes |
| --- | --- | --- |
| Discussions | ●●●●● | Lists, `latest` / `newest` / `oldest` / `top` sorts, tag filtering, slug URLs, pinned-first ordering, hide, rename, delete, load-more paging |
| Posts | ●●●●● | Reply, edit, hide, delete, the post stream, event posts ("renamed", "tagged"), attachments, likes, votes |
| Accounts & groups | ●●●●● | Flarum's group model — member, moderator, administrator — plus per-account preferences |
| Permissions | ●●●●● | Group permissions, per-tag scoped permissions, ownership policies, and the `allow_*` time windows ("reply", "10", "-1") |
| Notifications | ●●●●○ | In-box, unread badge, per-kind preferences, an email channel; five kinds are produced (`postLiked`, `discussionTagged`, `mentionedInPost`, `userMentioned`, `commentOnPost`) |
| Realtime | ●●●●● | Live posts, a live discussion list, live notifications, and "N viewing" presence — pushed over a WebSocket, never polled |
| Search | ●●○○○ | Discussion search and tag search from the search box. No user search, and no separate search index |
| Admin panel | ●●●●○ | Basics, appearance, mail, permissions, group order, the job queue, statistics, sitemap, tags, ranks, the user list and the extension toggle. The user list is a single flat page — its search and sort are not applied |
| SEO | ●●○○○ | A real `sitemap.xml`, sitemap sets and `robots.txt`; but the HTML is a boot shell, with no server-rendered discussion content |

## First-party extensions

| Extension | Upstream | Coverage | Notes — what is here, and what is not |
| --- | --- | --- | --- |
| Tags | `flarum/tags` | ●●●●○ | Hierarchy, drag-to-reorder, primary and secondary tags, restricted tags with scoped permissions, tag pages with a per-tag default sort, a composer picker, an "edit tags" control, a `tag:` search gambit, an admin tree page. *Not ported:* the old `app.tagList` API, the "tags on the home page" option |
| Likes | `flarum/likes` | ●●●●○ | Like and unlike, counts, the `like_own_post` policy, notifications, and the preference row. *Not ported:* the "liked by" line under a post, the likers modal, the profile tab |
| Mentions | `flarum/mentions` | ●●●○○ | `@username` is stored, the mentioned account is notified, and `mentionedBy` works. *Not ported:* composer autocomplete, the quoted `@"Display Name"` form, post / group / tag mentions, the "mentioned by" modal |
| Lock | `flarum/lock` | ●●●●○ | Locks a discussion, with the moderator permission and the ability for a moderator to reply anyway. *Not ported:* the "X locked this" event post and the notification |
| Sticky | `flarum/sticky` | ●●●●○ | Pins a discussion, and honours upstream's ordering rules — the default sort, always on a tag page, configurable on the all-discussions page. *Not ported:* unread-only pinning (there is no read-state table), the first-post excerpt, the event post |
| Suspend | `flarum/suspend` | ●●●●○ | Suspend with a reason, a message and an end date; a suspended account is treated as a guest everywhere; the suspension notice appears on boot. *Not ported:* suspension notifications |
| Markdown | `flarum/markdown` | ●●●●○ | The forum's own Markdown engine, with tables, task lists, strikethrough, `||spoiler||` and a composer toolbar. Raw HTML is escaped on purpose. *Not identical to:* upstream's Litedown parser |
| Attachments | `fof/upload` | ●●●●○ | Upload, attach to a post, download, a shared library, hide and delete with ownership gates, every attribute the front end reads, and the `fof-upload.*` permissions. *Not ported:* thumbnails, watermarking, server-side resizing, the MIME allow-list, the media-manager page |
| Polls | `fof/polls` | ●●●○○ | Discussion polls, single and multiple votes, voter visibility, and poll creation from the composer or a post. *Not ported:* global polls, poll groups, image options, scheduled publishing, drafts, the polls directory |
| Gamification | `fof/gamification` | ●●●○○ | Upvotes and downvotes, ranks with an admin editor, a computed leaderboard with metric and period, a rankings page linked from the sidebar, and the vote / rank / points attributes. *Not ported:* vote notifications, movement and highlights, tag-gated voting, auto-assigned groups, the trending sort, the voters modal |
| Statistics | `fof/statistics` | ●●●●○ | Totals and a 30-day series behind an admin-only endpoint, with a dashboard widget and an inline chart. *Not ported:* the PNG export |
| Sitemap | `fof/sitemap` | ●●●●○ | A sitemap index, the per-set URL lists, `robots.txt`, "only what a guest can open" visibility, a cached rebuild on a schedule, and an admin page. *Not ported:* entries for `fof/pages`, which is not here |

## Languages

| Language pack | Coverage | Notes |
| --- | --- | --- |
| English | ●●●●● | The source |
| 简体中文 (`zh-Hans`) | ●●●●● | A vendored catalogue for every extension this port serves |
| Français (`fr`) | ●●●●● | The same |

The language selector appears when more than one locale is installed, an
account's own choice wins, a guest's choice is remembered in a cookie, and
the administrator sets the default.

## What is deliberately absent

Not "not yet" — *not there*, and here is why:

- **PHP extensions.** Nothing written for Flarum in PHP runs here. Each one
  needs a port.
- **Flags (reporting a post).** Not built.
- **Drafts.** Not built.
- **Private discussions.** Not built.
- **Subscriptions (email digests).** Not built. This is the last of Flarum's
  first-party extensions still missing; everything else in the table above is
  here.
- **Server-side rendering.** The page you load is a boot shell, so a link
  preview shows the forum rather than the discussion. The sitemap is what
  makes the content findable.

## Please come in

Guests can read everything. To post, reply, react or follow a discussion you
need an account — signing up takes a moment, and it is free.

Once you are in:

- **Introduce yourself.** Tell us what you make, what you sample, what you
  are stuck on. A forum with one post is a sad thing.
- **Ask the obvious question.** The one you think everyone already knows. It
  is the most useful question a forum gets.
- **Post the thing you made.** A beat, a patch, a sample pack, a failure.

## Tell us what you want, and what is broken

This forum is under active development, and the matrix above is the honest
state of it. That also makes this the best possible time to say what you
need, because the gaps are cheap to fill right now.

**Wishes.** If a feature from the list above is the one you would actually
use, say so — and say what you would do with it. "Polls, because I want to
pick the next sample-pack theme" is worth more than a vote count, because it
tells us which missing surface is worth porting first.

**Bugs.** If something looks wrong, does nothing, or errors, please say so.
The reports that get fixed fastest include:

- the **URL** you were on, and the exact step that broke it;
- what you **expected** and what actually **happened**;
- whether you were **signed in**, and as what;
- your **browser and device**;
- a **screenshot**, if the page looked wrong rather than failing loudly.

An unrouted page here answers with the forum shell rather than an error, so
"the button does nothing" is genuinely useful information — it usually means
a request went somewhere that does not exist yet, which is invisible from
the outside.

**Issues.** If it is bigger than a bug — a missing extension, a behaviour
that does not match Flarum, a fundamental thing you disagree with — open a
thread and make the case. The source is public at
[github.com/incurl/riff](https://github.com/incurl/riff), and an issue there
is welcome too.

## One last thing

Almost none of this was written by a committee, and none of it is finished.
The parts that are ●●●●● are the parts somebody needed and built. The parts
that are ○○○○○ are the parts nobody has needed yet.

If you want one of them, that is how it starts.

Welcome aboard.


---

*Also available in [简体中文](forum-welcome.zh-Hans.md) and [Français](forum-welcome.fr.md).*
