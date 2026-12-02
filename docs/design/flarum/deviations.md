# Known deviations from upstream Flarum

The forum reimplements Flarum 2.x's contract, not Flarum's PHP code.
This document lists where the two deliberately differ, so nobody has to
rediscover it by diffing the upstream source.

## 1. The frontend source is vendored, not the host's

Upstream Flarum's frontend lives in the `flarum/framework` monorepo
alongside its PHP backend. riff has no Flarum frontend, so the frontend
was vendored from the upstream `flarum/framework` repository (branch
`2.x`) into `pb/flarum/frontend/packages/`:

```
pb/flarum/frontend/packages/core/            the upstream forum/admin/common SPA
pb/flarum/frontend/packages/webpack-config/  the upstream build config
pb/flarum/frontend/packages/tsconfig/        the upstream TypeScript config
pb/flarum/frontend/packages/prettier-config/ the upstream formatting config
```

The source is **unmodified**. The build was adapted in three places,
all in `package.json` and the workspace layout:

- the upstream monorepo is a Yarn workspace; riff drives npm, so the
  `yarn` calls in the build scripts became `npm` calls;
- the upstream build reads `packages/composer.json` for the bundle
  namespace; riff keeps a minimal file with the same `name` field and
  no PHP metadata;
- the upstream build copies the `xslt-polyfill` out of `node_modules`;
  the script is unchanged.

The npm workspace root sits at `pb/flarum/frontend/` (its
`package.json` and `package-lock.json`), one level above `packages/`,
so the upstream workspace globs (`packages/core`, and so on) resolve
unchanged. The Go `frontend` package and the npm workspace share the
directory: the Go side embeds `frontend/ui/`, the npm side builds
`frontend/packages/core/dist/`.

**The upstream frontend is MIT licensed** and is vendored with its
licence and provenance recorded in `pb/flarum/README.md`.

## 2. No PHP runtime, no Composer extensions

Upstream extensions are Composer packages with PHP `extend.php` files.
They cannot run here. A Composer extension's *behaviour* can be
reimplemented as a Go plugin; its code cannot be installed.

## 3. The account store is the host's PocketBase `users`

Upstream Flarum has its own `users` table with its own registration,
verification and password-reset flows. The forum reuses the host's
PocketBase `users` collection and has no account endpoints at all. See
[the shared users boundary](shared-users.md).

## 4. Sessions are cookie + bearer, not Laravel sessions

Upstream uses a Laravel session with a CSRF token in the session store.
The forum uses a PocketBase auth token in an HttpOnly cookie plus a
double-submit CSRF token in a readable cookie, and accepts a bearer
token for API clients. The frontend's `Session` class needs no change:
it reads the CSRF token from the boot payload and echoes it in the
`X-CSRF-Token` header.

## 5. The base path is a first-class mount point

Upstream Flarum assumes it owns the host. The forum is mounted under a
configurable base path, and every route, asset URL and cookie is scoped
to it. Upstream's frontend already supports a `basePath`, so this needs
no frontend change — but it is a shape upstream does not itself deploy.

## 6. Tags and Likes are first-party, not upstream extensions

Upstream ships Tags and Likes as separate Composer extensions. Here they
are Go plugins inside the forum module, built in as the reference
implementation of the three-layer plugin flow. Their collections are
`forum_tags` and `forum_likes` rather than `tags` and `post_likes`.

Their **behaviour** follows upstream: the Tags plugin mirrors
`flarum/tags`' resource schema and its primary/secondary tag model, and
the Likes plugin mirrors `flarum/likes`' `isLiked` / `likesCount` /
`canLike` attributes, its `likes` relationship (capped at four likers,
the current user's first) and its unique `(post, user)` index.

Their **front ends** are real Flarum extensions, in upstream's layout
under `pb/flarum/frontend/packages/plugins/<name>/` — a `composer.json`
(the plugin's composer name, `riff/tags` / `riff/likes`), a `js/`
directory with `forum.js` and `admin.js` entries and a
`webpack.config.cjs`, and a `style.css`. They build with the vendored
`flarum-webpack-config`, so the bundles share core's externals (a
`flarum/...` import compiles to `flarum.reg.get('core', ...)` and never
duplicates core) and its babel preset (JSX compiles to Mithril's `m`).
Each bundle assigns itself onto `flarum.extensions` under the id
derived from the composer name — `riff-tags` / `riff-likes` — which is
what the boot shell's `app.bootExtensions(flarum.extensions)` reads.
`scripts/build_flarum_spa.sh` builds and stages all three bundles plus
the stylesheets into the embedded tree.

Three front-end deviations are deliberate:

- **Likes gets a button and a settings row.** The Likes bundle extends
  `CommentPost`'s `footerItems` with a like/unlike button, and
  `NotificationGrid`'s `notificationTypes` with the "notify me when someone
  likes my post" row; the Tags bundle extends `DiscussionListItem`'s
  `infoItems` with tag badges. Everything else upstream ships (the likers list
  under a post, the user profile's "Likes" tab, and the
  `filter[liked]`/`filter[likedBy]` searchers that feed it) is not
  implemented.
- **Tag badges are LINKS.** A badge points at the tag's page (`/t/<slug>`) via
  the same `Link` the tags extension registers, since the port has a tag
  route.
- **No locale files.** The port has no extension-locale pipeline, and
  the translator renders a missing key as the key itself, so the
  extension strings are literal English rather than `trans()` calls.
- **The asset layout is the frontend's, not upstream's compiler's.**
  Upstream's PHP asset compiler moves the flat webpack output into
  `js/<extensionId>/`; this port has no such compiler, so the shared
  webpack config writes that layout directly (`chunkFilename` is
  `js/<namespace>/[name].js`). The runtime's chunk url is upstream's
  formula — `${jsChunksBaseUrl}/${namespace}/${urlPath}.js` — so the
  two have to agree, and the namespace comes from the same
  `extensionId.cjs` on both sides.
- **The stylesheets are compiled with the npm `less` package, not
  less.php.** Upstream compiles `less/forum.less` and `less/admin.less`
  with less.php and serves `forum.css` and `admin.css`; this port has
  no PHP, so `packages/core/build-less.cjs` compiles them with the
  `less` npm package. The Less tree itself is vendored unmodified from
  upstream. The compiled stylesheet is the same for both apps.
- **Translations are compiled from the vendored YAML.** Upstream compiles
  `locale/*.yml` into `forum-<locale>.js` / `admin-<locale>.js` with its
  PHP `AddTranslations` step; this port produces the same two bundles from
  `packages/core/build-locale.cjs`, with the same per-frontend key filter
  (`*.forum.*`/`*.lib.*` vs `*.admin.*`/`*.lib.*`) and the same `=> key`
  reference resolution. English only: the boot payload advertises `en`.
- **The session lives in the boot payload, and the caller is a
  resource in it.** The frontend reads `session.userId` and
  `session.csrfToken` and looks the caller up in the store by that id,
  so the payload carries both the session and the caller as a resource.
  `session.userId` is a STRING: the id is the PocketBase record id, and
  the frontend looks the record up by that exact value.
- **A logout does not revoke the token.** PocketBase's auth tokens are
  stateless JWTs with no server-side store, so a captured token keeps
  working until it expires (five days by default). Upstream Flarum's
  tokens are database-backed and are deleted on logout. The host's
  revocable credential is the personal access token.
- **Avatars come from PocketBase, streamed through the forum.** The
  picture is the shared `users` collection's built-in `avatar` file —
  the same one the Memos SPA and the admin UI show — served at
  `{basePath}/avatars/{id}` rather than linked at PocketBase's native
  `/api/files/...` URL, which lives at the listener root the forum
  does not own. A 404 means no picture, and makes the frontend draw
  initials. Upstream stores avatars under its own upload endpoint and
  can edit them from the profile; this port displays the shared file
  but does not implement the editor (`canEditAvatar` is false).
- **The admin app boots but cannot administer.** It gets an admin
  shell (the `#admin-navigation` column and the `sideNavOffset`
  content) and an admin payload (the driver lists its boot walks, the
  forum's own plugin list as its extensions, the enabled-plugin list,
  the user count, and the forum's own settings). Settings and
  extensions are read-only here: riff's administration surface is
  PocketBase's at `/_/`, so those forms have nothing behind them.
- **The admin application is served only to an administrator**, exactly
  as upstream serves it (upstream's admin routes carry the
  `RequireAdministrateAbility` middleware). A non-administrator gets a
  403 rather than the shell. This is load-bearing: the admin app
  dereferences `app.session.user!.email()` at boot, so an anonymous
  visitor served the shell would get a blank page instead of a sign-in
  prompt.
  The administrator is **a member of the administrator group** (upstream
  derives `isAdmin()` from the group alone), or a PocketBase superuser —
  the union of the two, because riff's superusers are the instance's
  operators. See DECISIONS.md "An administrator is a MEMBER OF THE ADMIN
  GROUP, not a superuser".
- **The admin shell is served with `Cache-Control: max-age=0,
  no-store`**, the same header upstream sends (its admin middleware
  carries `DisableBrowserCache`). The shell carries the boot payload,
  and the payload changes with the instance, so a cached copy would
  replay a stale one — which reads as a blank page. The forum shell
  keeps its own caching behaviour.
- **The mail page renders, but the forum has no mail driver.** riff
  sends its mail through PocketBase's own SMTP configuration, so
  `GET /api/mail/settings` answers with upstream's shape but an empty
  driver-field set, and the bounce-reporting flags are false. The
  endpoint exists because the page fetches it on mount, and a 404
  would leave `response.data` undefined and throw.
- **An extender cannot touch `app.forum` or `app.session`.** The boot
  shell runs `app.load(payload)`, then `app.bootExtensions(...)`, and
  only then `app.boot()` — and `app.boot()` is what assigns them. An
  extender that reads `app.forum` throws at boot, so the bundles defer
  every request to `app.beforeMount`.

## 7. The permission model is Flarum's, but the storage is not

Upstream stores permissions in a `group_permission` table keyed by
group and permission key, with a scope column for resource-scoped
rules. The forum stores the same shape in `forum_permissions`. The
built-in groups have well-known ids rather than upstream's numeric ids,
because the ids travel through a PocketBase relation.

## 8. The Markdown renderer is riff's, not Flarum's

Upstream Flarum formats a post's Markdown server-side and returns
`contentHtml`. The forum does the same, with riff's own markdown engine
(`github.com/incurl/riff/markdown`) rather than a second renderer:

- the forum builds a plain `markdown.Service` and hands it to the API
  server;
- a post's `content_html` is the rendered HTML and `content` stays the
  Markdown source, so the frontend's edit form can send the source
  back;
- the rendered body is produced by the SAME goldmark instance the
  service parses with, so the HTML carries the same extensions (tables,
  strikethrough, task lists, linkify) as the AST.

**riff's `#tag` extension is not enabled.** It is riff's memos syntax
(a `#tag` becomes a memo tag), and it builds AST nodes with no HTML
node renderer — so enabling it makes the HTML renderer emit nothing for
the node and every `#tag` in a post silently vanishes from the rendered
body. In a Flarum post a `#tag` is literal text, which is what upstream
shows too.

**The `@mention` extension IS enabled, and it is the one exception.**
Upstream's `flarum/mentions` renders `@username` as a link to the
account's profile, and the forum does the same. It is enabled through
`markdown.WithMentionLinks`, which does BOTH halves — the parser AND
the HTML node renderer — because a mention node carries no source
segment: a renderer that emits nothing DELETES the mention from the
rendered body. With no href builder the mention renders as a `<span>`
rather than as nothing, so the text is never lost. The URL is the
forum's own user route (`/u/:username`), so the link resolves inside
the mount path. See the Mentions plugin.

**Raw HTML is escaped.** The frontend inserts `contentHtml` as trusted
HTML (`m.trust(contentHtml)` in flarum/forum/components/Comment.tsx),
so a raw HTML block in a post would be an injection vector. The
renderer therefore escapes raw HTML by default; `markdown/html.Options`
carries an `AllowRawHTML` opt-in for a caller that sanitises the result
afterwards.

**What still differs.** Upstream's formatter is configurable per
extension (a plugin can register its own formatter). The forum's
renderer is fixed, but a plugin can replace it through the container:
the API server depends on the `api.ContentRenderer` interface, not on
the markdown package.

## 9. The SEO shell is minimal

Upstream renders a server-side HTML skeleton with the discussion's
content in a `<noscript>` block. The forum's shell is a static document
that boots the SPA. There is no server-side content rendering.

## 10. The admin surface is partial

Upstream's admin app has a full settings page, a user list, a group
editor, a tag manager and an extension manager. The forum exposes the
settings read/write endpoints and the extension manifest endpoint, and
the admin SPA boots — but the forum does not yet implement every admin
screen's backend.

## 10a. The plugin settings are upstream's keys, but only the ones the server reads

Upstream's extensions register their settings on their extension page,
with upstream's own keys (`flarum-likes.like_own_post`,
`flarum-tags.min_primary_tags`, `fof-polls.maxOptions`, …). An
operator's saved setting therefore carries over, and the setting means
what it means upstream.

This port exposes the settings **the server READS** and no others. The
split is deliberate, and the audit that produced it is worth stating:

| Plugin | Upstream's settings | Exposed here |
| --- | --- | --- |
| `likes` | `like_own_post` | `like_own_post` |
| `mentions` | `allow_username_format` | `allow_username_format` |
| `tags` | `min/max_primary_tags`, `min/max_secondary_tags` | all four |
| `gamification` | about twenty | `allowSelfVotes`, `defaultMetric`, `defaultPeriod`, `rankAmt` |
| `polls` | eight | none |
| `sticky` | three | none |
| `lock`, `suspend`, `markdown`, `statistics`, `uploads` | none (permissions and custom pages only) | none |

`statistics` declares no settings in either column, and its admin surface is
a CUSTOM PAGE rather than a settings list — upstream's `StatisticsPage`, the
totals, the entity and period selectors and the chart, plus the mini widget
on the dashboard. That is the presentation half; the data half is
`GET /api/statistics`, and `statisticsEntities` travels on the forum document
to administrators only, exactly as upstream's `ForumResource` field does.

The chart is drawn as INLINE SVG rather than with upstream's `frappe-charts`.
The library is not in this port's dependency tree, and adding it for a single
admin page is a dependency decision; the shape is upstream's (two series,
this period against the previous one, the same windows). The one upstream
control that is NOT ported is the chart's PNG export button, because
`frappe-charts` is what implements the export — shipping a button that cannot
save a file would be the dead-affordance problem again.

**A setting nobody reads is a control that changes nothing.** The
`polls` plugin's `maxOptions` and `enableDiscussionPolls` were declared
as constants but never read — this port has no poll CREATION path, so
there is nothing for them to gate — and the gamification's
`firstPostOnly`, `autoUpvotePosts`, `upVotesOnly` and `viewRankingPage`
were declared and never read either. Exposing them would have put four
switches and two number fields on an admin page that changed nothing,
which is worse than their absence: the operator turns a switch and the
forum does not move.

The dead constants were REMOVED rather than exposed. The audit is
pinned by `TestForum_ThePluginSettingsAreTheOnesTheServerReads` and
`TestForum_TheAdminBundlesCarryNoDeadSettings`.

`fof-gamification.rankAmt` is the one gamification setting that came
BACK, because it gained a reader in the same pass: the rank stack next
to a member's name trims itself to it
(`plugins/gamification/js/models.js::ranksToShow`), and the forum
document publishes the value the frontend reads. A setting is a control
that changes nothing until something reads it, and then it is the
operator's knob.

**The tag COUNT RULES are a RANGE, not an exact count.** Upstream
writes the rule as `$min === $max ? "size:$min" : "between:$min,$max"`:
a minimum equal to the maximum is an exact count (one primary tag
means exactly one primary tag), while a minimum different from the
maximum is a range. This port always demanded "exactly the minimum",
so a set of two primary tags was refused even with
`flarum-tags.max_primary_tags` raised to two — the operator's setting
did nothing. The rule now matches upstream's.

**The TAGS extension page IS the tag tree.** Upstream's `flarum/tags`
registers a CUSTOM admin page (`Extend.Admin().page(TagsPage)`), and
the admin application renders a custom page INSTEAD of the plain
settings list. The page has two tabs: the tag TREE — primary and
secondary tags, with create buttons and drag-to-reorder — and the
count settings.

This port carries that page: `TagsPage` and `EditTagModal` live under
`pb/flarum/frontend/packages/plugins/tags/js/admin/`, and the four
count settings are on the page's second tab rather than in the plain
registry. A plugin that registers a custom page must NOT also register
plain settings: the two would fight over the same page.

ONE FIELD OF THE MODAL IS ABSENT, because the server has no
counterpart: the icon IMAGE (upstream's `IconImageInput`, which uploads a
picture). The port's tag resource carries no icon-image attributes, so
the input would upload to an endpoint that does not exist.

**THE PARENT FIELD IS THE ONE PLACE THIS PORT GOES FURTHER THAN UPSTREAM.**
Upstream's `EditTagModal` has no parent field: "Create secondary tag" makes an
UNPLACED tag, and the administrator then DRAGS it under a primary tag on the
Tags page. So the one thing they want when they create a secondary tag — to
say which primary tag it belongs to — is left to a drag, and the created tag's
`parent` is null until they make it. This port's modal offers a "Parent tag"
select on EVERY existing tag and on a new secondary tag — hidden only for
"Create primary tag", where a parent would contradict the button that opened
the modal. Choosing a parent on a PRIMARY root demotes it to that tag's child
(the write path below), so the field is the modal's only way to move a tag into
the tree. The options are the ROOT tags only, and the tag being edited is never
one of them. The Tags page also carries a `+` on every primary tag that opens
the modal with the parent preselected. The select reads `tagParent.js`'s pure `parentOptions`, so the rule
"a child cannot be a parent, an unplaced tag is not in the tree yet" is one
function with a unit test rather than an `if` inside a component.

The write path had to be fixed for that to work at all. `parent` is the
two-level tree's edge, and the three columns that describe it (`parent`,
`position`, `is_primary`) have to agree — see `resolveTagParent`: a named
parent makes the tag a CHILD (not primary, no position of its own), asking for
`isPrimary: true` makes it a ROOT (so it loses its parent), and a body that
asks for both is refused with a 422 rather than guessed at. The parent itself
must exist, must be a ROOT (a grandchild would be listed nowhere: the page
renders one level), and cannot be the tag itself. And a body that names
`parent` as empty now CLEARS it — it used to be indistinguishable from a body
that said nothing about the parent, so a tag the administrator had just pulled
out of one primary tag's list stayed nested under it.

**The gamification and polls SETTINGS PAGES are not ported.** Upstream's
`fof/gamification` uses a custom page with a rank editor and an image
uploader, and `fof/polls` groups its settings into four fieldsets.
Those two plugins register their settings with the plain registry, so
the form is the standard settings list rather than upstream's bespoke
page.

**The RANKS have an API but no editor.** Upstream's rank editor lives on
that custom page: a row per rank with a name, a colour and a points
threshold, saved as the page changes. This port serves the whole
surface underneath it — `GET /api/ranks` (public: a rank is drawn next
to a member's name on every post), `POST /api/ranks`,
`PATCH`/`DELETE /api/ranks/{id}` (administrator only, with the POST
twins the admin application's method override needs), and a
`plugin.ResourceSerializer` so `user.ranks` resolves to RESOURCES rather
than identifiers. The page is the one piece missing, because the admin
application renders a custom page INSTEAD of the plain settings list
(see the tags page above) and a rank editor that took the page would
remove the four settings unless it re-implemented them as a tab.

**The admin payload carries the SORT MAPS.** The tags page lists a
tag's DEFAULT SORT from `app.data.sortMaps`, so that a sort an
extension added can be chosen for a tag without that extension knowing
anything about tags. The map is keyed by resource and maps the sort's
URL key to the API sort behind it — the same shape the forum's own
`DiscussionListState.sortMap()` builds. An empty map is not a harmless
omission: the dropdown would offer only "No preference".

**The settings are STRINGS in the admin payload.** Upstream's settings
column is TEXT, so `Settings::all()` hands the admin application a map
of strings and the application types every setting as `Stream<string>`.
This port's `forum_settings.value` column is a JSON field, so a stored
value arrives as the JSON type it was written as — a number as
`float64`, a boolean as `bool`, and in practice as raw JSON bytes
(`types.JSONRaw`). The admin payload normalises every setting to a
string, so the form sees what upstream shows it. Without that, a number
lands in a stream typed as a string and the form saves it back as a
number, and a boolean switch reads `value !== '0'` against a value
that is neither `"0"` nor `0`.

**The two halves of the contract are separate.** The Go side declares
the settings the server reads (`plugin.AddSettings`), and the plugin's
admin bundle registers the form that edits them
(`Extend.Admin().setting(...)`). The admin application renders a
setting that a bundle registered and nothing else, so a declared
setting with no bundle is a setting the operator cannot reach. Both
halves must agree on the KEY, and the test pins that they do.

## 11. The permission rows cannot express ownership

Upstream Flarum's policies take the actor AND the subject, and the
POLICY is what ties a group row to a subject: `Gate::allows()` asks
the policies first and falls back to `isAdmin() || hasPermission()`
only when no policy covered the question.

This port keeps the rows and the policy shape, and the policies are
ported one for one — the core's `DiscussionPolicy::rename()` and
`PostPolicy::edit()`, and the tags extension's
`DiscussionPolicy::tag()`, each with its `allow_*` setting. What the
permission service alone cannot express is the OWNERSHIP half ("your
own post"), so the handlers ask the policy question themselves.

The rules are therefore upstream's:

| action | the author | anyone else |
| --- | --- | --- |
| edit a post | while `allow_post_editing` permits | `discussion.editPosts` (the moderator group) |
| rename a discussion | while `allow_renaming` permits | `discussion.rename` (the moderator group) |
| change a discussion's tags | while `allow_tag_change` permits | nobody — the `tag` ability is a policy, not a group permission |
| delete a post or discussion | always | the moderator group |

Two differences from upstream remain, both deliberate:

- the permission KEY names differ (`editPost` here, `discussion
  .editPosts` upstream), because the forum's keys are flat. The ADMIN
  surface translates between the two dialects
  (`pb/flarum/domain/permission_keys.go`): the admin application is
  upstream's own frontend and speaks upstream's names, while the
  forum's handlers and seeded rows use the flat names. Without the
  translation the permission grid writes keys no handler reads, so
  granting a permission would change nothing;
- the settings table starts EMPTY, where upstream writes its defaults
  at install. The readers fall back to upstream's installed values, so
  the policies behave the same.

The admin surface's WIRE FORMAT is upstream's, and it is not JSON:API:
`POST /settings` takes the settings map itself and answers an empty
204, `DELETE /settings` takes `{keys, extensionId}`, `POST /permission`
takes `{permission, groupIds}`, and `POST /groups/order` takes
`{order}`. There is no `GET /settings`: upstream has none, and the
settings reach the admin application through the boot payload.

## 12. The access-token list holds the current session only

Upstream lists every access token of the account: the session tokens
and the developer tokens, with their title, device, last IP address and
last activity.

This port cannot. A PocketBase auth token is a **stateless JWT** — the
whole payload is signed, and there is no stored token row to enumerate
— and the forum does not mint developer tokens at all. So the list
holds the caller's current session and nothing else, and the developer
list is empty.

The endpoint still exists and still answers with a JSON:API **array**:
the frontend joins the session and developer answers with
`Promise.all([...]).then(([sessions, developerTokens]) => …)`, and a
single object is not iterable, so the destructuring fails with "e is
not iterable".

## 13. The API honours `X-HTTP-Method-Override`

Upstream's frontend rewrites every method other than GET and POST into
a POST with the intended method in the `X-HTTP-Method-Override` header,
and upstream's API carries a `FakeHttpMethods` middleware that reads it
back. This port does the same for the routes the frontend calls with a
non-POST method: the route is registered for both verbs and the
handler resolves the effective method.

The middleware itself is not ported: upstream's is a PSR-15 layer, and
PocketBase's router matches on the request method before any
middleware runs, so the override has to be resolved inside the
handler rather than in front of the router.

**An API path that does not exist answers with the memos SPA's
`index.html` and a 200, not with a 404.** The SPA's catch-all is a
method-less `/{path...}`, and it is the least specific route in the
mux, so it answers everything the forum does not. The frontend's
request helper throws on a non-2xx, so a 200 with an HTML body is the
worst outcome: the caller tries to parse a page of markup as data.
Every forum API path the frontend calls has to exist.

## 14. Attachments are a first-party plugin, because upstream's core has none

Upstream Flarum v2.0.0's **core has no attachment support at all**:
the `post_attachments` table and the `Post->upload()` relationship
were removed from the core, and the core frontend carries no attachment
code either. Attachments live in the `fof/upload` extension — the
de-facto standard for Flarum 2.x and the successor to
`flagrow/upload`.

The forum implements them as the first-party **Uploads plugin**
(`pb/flarum/plugins/uploads/`), mirroring that extension's contract: the
resource type is `files`, the six `fof-upload.*` permissions are declared and
seeded, and upstream's own routes are served beside the port's (`/api/fof/upload`
for the upload, `/api/fof/uploads` and `/api/fof/upload/shared-files` for the
listing, `/api/fof/download/{uuid}` for the bytes,
`/api/fof/upload/delete/{uuid}`, `/api/fof/upload/hide`). The full audit is
`uploads-alignment-handoff.md`.

The differences from the extension, all deliberate:

- **THE BYTES ARE SERVED BY THE FORUM'S OWN ROUTE** at
  `{basePath}/files/{id}`, with `/api/fof/download/{uuid}` as an alias of the
  same handler. Upstream's `fof/upload` serves the bytes from its own storage at
  a URL the extension owns; this port keeps the bytes in PocketBase's filesystem
  (so PocketBase's own S3 configuration applies — the instance's storage
  setting is written to `app.Settings().S3`) and streams them through the
  forum, because PocketBase's native file URL lives at the root of the listener
  the forum does not own.
- **THERE IS NO THUMBNAIL.** Upstream's extension generates a WebP thumbnail at
  upload time and stores `thumbnail_url`; the port stores the image's dimensions
  instead, which is what the frontend needs to lay the image out before it
  loads. The three thumbnail attributes are `null` — which is what the frontend
  reads as "use the original" — and the four thumbnail settings are NOT declared,
  because a setting nobody reads is a control that changes nothing. The memo
  attachment surface already generates thumbnails on demand
  (`?thumbnail=true`), and the forum's file route could adopt the same
  mechanism — but it does not yet.
- **THERE IS NO WATERMARKING, RESIZING, MIME ALLOW-LIST OR ADAPTER LAYER.**
  Upstream's extension has a storage-adapter abstraction (local, S3, Qiniu, …), an
  image pipeline, and a MIME allow-list enforced against the file's detected
  type. This port relies on PocketBase's own filesystem (whose S3 configuration
  the instance's storage setting drives), stores the file as it was uploaded,
  and derives the type from the file NAME —
  serving anything non-inline as a download, which removes the same class of risk
  from the serving side. A MIME allow-list is a candidate follow-up.
- **NO MEDIA MANAGER.** The routes its page calls exist (listing, hide, delete),
  but the admin-side page itself is not ported; the composer offers the file
  picker, and `fof-upload.canUpload` is the flag it branches on.
- **`bbcode` IS MARKDOWN.** Upstream renders its template's HTML
  (`<a href><img></a>` for an image); this port's posts are Markdown and the
  composer inserts the string verbatim, so `bbcode` is `![](url)` for an image
  and `[name](url)` otherwise. An HTML embed pasted into a Markdown post would be
  escaped, because the forum renders raw HTML inert on purpose.

## 15. Notifications are limited

Upstream's notification system is a per-extension blueprint registry
with a large catalogue of notification types. The forum's
`forum_notifications` collection carries the notification kinds the
first-party plugins produce (`postLiked`, `discussionTagged`,
`mentionedInPost`, `commentOnPost`, `userMentioned`).

**The kind is the `type` field, and the collection is the authority on
what it may be.** A `SelectField` refuses a value it does not allow, so
a kind the collection does not carry cannot be written at all. Each
plugin that produces a kind its upstream blueprint names differently
WIDENS the collection, idempotently — the Mentions plugin adds
`userMentioned` (upstream's `UserMentionedBlueprint::getType()`) and
keeps the `mentionedInPost` the collection already carried.

**The kind is PUBLISHED as `contentType`, not as `type`.** The
vendored SPA looks a notification's component up by that name
(`NotificationType.tsx` reads `notification.contentType()` and uses it
as the key into `app.notificationComponents`), so a notification that
carries the kind under any other name renders an EMPTY ROW — while the
unread badge still counts it, because the badge reads `isRead`. The
symptom is a badge with a blank list. `contentType` and `content` are
published ALONGSIDE the old names rather than in place of them, so the
rename is additive.

## 16. The deferred items

The following are **roadmap**, not v1:

- the Goja sandbox hook layer (`backendKind: js-sandbox` is accepted by
  the manifest but refused by the manager with an explicit message);
- plugin package signing and marketplace manifest checks;
- upstream's **subscriptions** extension. Mentions, tags, likes, lock,
  sticky, suspend, polls, gamification, statistics, markdown and uploads
  are all built; subscriptions is the remaining first-party extension.

### 16b. What `tags` implements in the SPA, and what it does not

Upstream's `flarum/tags` is the largest first-party front end here, and it was
the least aligned: the port registered ONE extender where upstream registers
six plus a route model. The gap is now closed for navigation, labelling and
filtering, and still open for authoring.

**Built** (upstream's names, adapted where the port's core differs):

- `Extend.Routes()` — `tags` at `/tags` (the taxonomy as tiles) and `tag` at
  `/t/:slug` (the ordinary index page filtered to one tag), plus `helper('tag')`
  so every link uses the pretty URL. Before this there was no tag page at all,
  and the label was deliberately a non-link.
- `addTagLabels()` — all three halves: labels on a list item, a linked tag stack
  above a discussion's title, and the hero's colour from the first tag.
- `addTagFilter()` — the route param reaches the search state, the request sends
  `filter[tag]`, and the page wears the tag's hero, title and button colour.
- `Extend.Model(Discussion).hasMany('tags').attribute('canTag')` — so
  `discussion.tags()` is the model method upstream's code calls.
- The `allow_tag_change` setting, which the server READ but nothing could set.
- `addTagComposer()` — the composer's tag picker, the tags travelling with
  the discussion, a tag page's tag preselected, and the minimums enforced
  before submitting.
- `addTagControl()` — the discussion page's "Edit tags" button, which opens
  the same picker seeded with the discussion's CURRENT tags and saves the
  result as the `tags` relationship.
- The `discussionTagged` post type — the event post that records that a
  discussion was retagged, and the component that renders it.
- The four COUNT settings on the forum document (`minPrimaryTags` and its
  three siblings), so the picker knows the limits before an author chooses
  anything. The server enforces the same counts, so a picker that ignored
  them would let an author compose a discussion the server then refuses.

**Not built**, and why each is a real absence rather than an oversight:

- `extendRealtime` — there is no realtime extension to hook. Upstream's
  `flarum/realtime` is a separate websocket daemon plus a queue; this port runs
  one binary. What it has instead is **live refresh**: while a page is visible it
  revalidates on an interval, and it revalidates when a backgrounded tab comes
  back (`core/src/forum/utils/liveRefresh.ts`, used by `IndexPage` and
  `DiscussionPage`). It is not a transport — nothing is pushed, and the
  notification badge deliberately stays stale until the list is opened, because
  `newNotificationCount` is a client-side counter that a poll would resurrect.
- `addTagSlugDriverLabels` — no slug driver labels.

**Now built** (they were listed here as gaps, and are recorded so the list stays
honest about what a reader can expect to find in the code):

- A tag's LABEL in a discussion list item is upstream's `TagLabel`, markup for
  markup (`helpers.js::tagLabel` / `tagsLabel`, `style.css`): the tag's colour
  is the label's BACKGROUND (`--tag-bg`), the name sits in
  `TagLabel-text > TagLabel-name`, and `text-contrast--dark`/`--light` picks
  the reading colour. The port drew a `.TagsLabel-dot` beside the text
  instead, and lost the wrappers. The `:root` defaults from upstream's
  `root.less` (`--tag-bg: var(--control-bg)`, `--tag-color:
  var(--control-color)`) are what give an UNCOLOURED tag its background.
  `tagPath` now builds a PREFIXED url through `app.route` — the unprefixed
  `/t/<slug>` made the hero labels and the `/tags` tiles land on the index on
  a `/forum` mount.
- `addTagList` (`js/addTagList.js` and `js/components/TagLinkButton.js`) —
  the taxonomy as NAVIGATION rather than a page the reader has to know the
  URL of: the index sidebar carries a "Tags" link, a separator, the
  POSITIONED tags and a cloud of up to three UNPLACED ones (by discussion
  count), plus a "More..." link when there are more. The list reads the
  shared `app.tagList`, so the sidebar, the labels and the `/tags` page
  are one list and one request.
  **THE TAXONOMY PAGE SUPPRESSES THE LIST**: upstream sets
  `app.current.set('noTagsList', true)` on it, because the page IS the
  list and the sidebar would say the same thing twice.
  **THE TAG LINK'S ROUTE IS COMPUTED IN A STATIC `initAttrs`**: the core
  calls the STATIC `Component.initAttrs(attrs)` when a component is
  created, so an instance method of the same name is never called — the
  route was never computed and every tag link rendered with an EMPTY
  href (the names appeared in the sidebar and none of them went
  anywhere). **THE LINK'S CONTENTS ARE AN `ItemList`, NOT AN ARRAY**:
  the view calls `.toArray()` on the result, and an array has no such
  method, so the whole sidebar render threw.
- `app.tagList` (`js/states/TagListState.js`) — upstream's
  `js/src/common/states/TagListState.ts`. The state hangs on the application
  (`app.tagList = new TagListState()`) in BOTH the forum and the admin
  bundle, because they are two applications with two `window.app`s — a state
  shared across the two would carry one application's loaded-includes into
  the other's. The shared `loadTags()` helper AND the admin tag page both
  read it, so the tag list is ONE request for the whole page load: the
  helper used to issue its own request, and the admin page had a THIRD copy
  of it. **THE STATE MEMOIZES THE INCLUDES IT HAS LOADED**: a second
  `load(['parent'])` after the first does NOT go to the server, and a
  `load(['parent', 'children'])` asks only for `children` — a request for
  `parent` again would fetch it again.
- `addTagsHomePageOption` (`js/admin/addTagsHomePageOption.js`) — the
  administrator picks the forum's front page on the Basics page, and the
  taxonomy is one of the choices. The option is a PATH, and the path has to
  be the ROUTE's path exactly (`/tags`) — the Basics page stores it in
  `default_route`, the forum document publishes it as `defaultRoute`, and
  the application matches it against the routes to decide which one becomes
  the forum's front page. A path that names no route is a DEAD OPTION: the
  Basics page offers it, the administrator picks it, and the forum falls
  back to the index page with no error anywhere. The label is a plain string
  rather than upstream's `flarum-tags.admin.basics.tags_label`, because the
  core's English catalogue carries no extension namespace — a `trans()` call
  would render the raw key in English, which is the defect the catalogue
  rule exists to prevent.
- Upstream's `getSelectableTags` rule in the picker (`js/utils/selectableTags.js`):
  a new discussion offers only the tags whose `canStartDiscussion()` is true, and
  an existing one offers `canAddToDiscussion()` plus the tags it already carries
  — so a restricted tag the caller may not use is not offered. This is
  load-bearing rather than cosmetic, because a restricted tag's scoped
  permission is really enforced server-side.
- A tag's `defaultSort` (`helpers.js::tagDefaultSort`, wired in `addTagFilter`).
  It stays CLIENT-side because the stored value is a URL key and
  `DiscussionListState.sortMap()` is the only copy of that mapping; the tag
  page's first request waits for the tag list, because `/t/<slug>` mounts before
  `loadTags()` resolves.
- `isHidden`, via upstream's `HideHiddenTagsFromAllDiscussionsPage`: the
  unfiltered discussion list drops every discussion carrying a hidden tag, and
  any filter turns the exclusion off — which is what keeps a hidden tag's own
  page from going blank.
- `filter[tag]` breadth, to upstream's `TagFilter` value contract: a list of
  AND-ed OR-groups (`filter[tag]=a,b` is either; a repeated key or an indexed
  array is several groups), the `untagged` pseudo-tag, and per-filter negation
  through `filter[-tag]`. All three HTTP spellings are read because the client
  chooses between them — the gambit produces the indexed form.
- `TagSearcher`, and the `tag:` gambit that feeds it: `GET /api/tags?filter[q]=`
  is a PREFIX match on a tag's name or slug (upstream's `FulltextFilter`), and
  `tag:slug` / `-tag:slug` in the search box write the same `filter[tag]` the
  tag page's route param writes.

**One deliberate addition**, recorded because upstream does not have it:
upstream registers `TagSearcher` and ships NO client-side search source — its
core dropdown lists discussions, posts and users. With the searcher and nothing
else, a tag with no discussions yet would be findable by nothing, so the plugin
adds a `tags` section to `GlobalSearch.sourceItems`
(`js/components/GlobalTagsSearchSource.js`, gated on `canViewForum` like the
discussion and post sections). Its labels are untranslated English, because this
port ships no locale bundle for the extension.

`addTagsPermissionScope` IS ported: a restricted tag gets its own column in the
admin permission grid, and the grant is stored with the tag's id as its scope.
Three adaptations were needed, and each one is load-bearing:

1. **The scope is stored in a COLUMN, not in the permission string.** Upstream's
   `group_permission` table has no scope column — the scope is part of the
   permission string, so a restricted tag's grant is the literal row
   `tag5.startDiscussion`. The port splits the key into the forum's own
   permission name and the scope, so the key has to be rebuilt when it is read.
2. **The tag's id is NOT numeric here.** Upstream's tag ids are integers, so
   upstream's own frontend writes `tag5.startDiscussion`. This port's tag ids
   are PocketBase ids — 15 characters of digits and letters — so the scoped key
   is `tagabc123def456ghi.startDiscussion`. A parser that demanded a numeric id
   never split it, and the grant was stored as a GLOBAL row: a restricted tag
   that granted access to everybody.
3. **A restricted tag asks the SCOPED question ALONE.** Upstream's
   `User::hasPermission` is an exact string match, and upstream's `TagPolicy`
   returns the scoped answer for a restricted tag — so the global fallback in
   `Gate::allows()` is never reached, because the policy covered the question.
   The port fell back to the global grant, so a restricted tag restricted
   nobody: the member group holds `startDiscussion` globally. The scoped check
   is `domain.PermissionChecker.CanScoped`, and the tag plugin asks it for a
   restricted tag.

Two adaptations worth recording, because the upstream code would NOT work here
if copied:

1. **The hero colour.** Upstream's `addTagLabels` writes `view.attrs.style` and
   mutates `view.attrs.className`. This port's `Hero.view()` renders
   `style={this.style()}` and `classList('Hero', this.className())`, so the
   attrs are never consulted — the extension overrides `style()` and
   `className()` instead.
2. **`include=tags`.** Upstream pushes `tags,parent` into the list request's
   `include`. This port's `included` array can now reach a plugin's resources —
   the polls work added the `ResourceSerializer` extension point, and the walk
   dispatches on the RELATED type — but the tags plugin does not register one,
   so a tag resource is still not buildable from the walk. The store is filled
   by `GET /api/tags` instead, which loads every tag once per page load, and
   `discussion.tags()` resolves against it. Asking for an include the server
   cannot answer would be a silent half-answer — which is exactly what an
   earlier attempt at `filter[tag]` produced. A tag serializer is the natural
   next step: it would also let `included` carry the tags a discussion shows.

That last one is the reason `discussion.tags()` is guarded: `Model.hasMany` maps
a relationship's identifiers through the store WITHOUT dropping the ones that
have not arrived, so `sortTags` filters falsy entries rather than throwing on
`position()` and taking the whole list down with it.

Two more adaptations, both forced by the composer:

3. **THE CHOSEN TAGS LIVE OUTSIDE `composer.fields`.** Upstream puts them
   there (`this.composer.fields.tags`), but this port's `fields` map is typed
   `Record<string, Stream<any>>` — a plain array in it would be read as a
   Stream, and every read would be `undefined`.
4. **THE EVENT POST'S CONTENT IS AN ARRAY, NOT A STRING.** Upstream's
   `DiscussionTaggedPost::buildContent` returns `[oldTagIds, newTagIds]` and
   the frontend reads `post.content()[0]` — the first element, not the first
   character. The port's `content` column is an editor field (text), so the
   array is stored as its JSON text and the API DECODES it back into an
   array for a non-comment post (`api.postContent`). A comment's content is
   prose and stays a string.
5. **CREATING A DISCUSSION WITH TAGS IS A DIFFERENT QUESTION FROM CHANGING
   ONE.** Upstream's `DiscussionPolicy::tag()` governs changing the tags of a
   discussion that EXISTS: the author may, while `allow_tag_change` permits
   it, and a moderator may through the `discussion.tag` permission. A
   discussion being CREATED has no author to be "the author who may still
   change it", and `allow_tag_change` is explicitly about changing tags AFTER
   posting. The port's relationship writer asked the changing question on
   create, so every tagged create answered 422 — the composer could offer a
   picker whose result the server refused. The writer now branches on
   `req.Creating` and asks the ordinary question instead: may this actor
   start a discussion with this tag (`canStartDiscussion`, the same answer
   the picker used to decide whether to offer it).

### 16c. What `polls` implements in the SPA, and what it does not

Upstream's `fof/polls` is a large extension — discussion polls, global polls,
poll groups, image uploads, scheduled publishing, a drafts workflow, a polls
directory page and a ranking board. This port implements the CORE of it, and
the alignment work closed the gaps that made even that core misbehave.

**Not ported**, and each is a surface of its own where half is worse than none:

- **global polls** (`post_id` null, a dedicated page, `isGlobal`'s write path);
- **poll groups** (`fof/polls`'s `poll_groups` and their pages);
- **image uploads** (the poll's image, the option's image, the WebP conversion);
- **scheduled publishing** and the **drafts workflow**;
- **the polls directory page** and the ranking board;
- **the admin settings page** — this port's polls have no settings of their own
  (`maxOptions` and `enableDiscussionPolls` were declared but nothing read
  them, and a control that changes nothing is worse than no control — see
  §10a);
- **the COMPOSER path — ported, through a seam rather than a control.**
  Upstream has two ways to create a poll: an "Add poll" button in
  `DiscussionComposer`/`ReplyComposer` (which stores the poll on
  `composer.fields.poll` and threads it into the post's create request as
  `data.poll`), and a post moderation control. BOTH are here now. The composer
  needed an extension point, and it is `plugin.PostContributor`
  (`pb/flarum/plugin/extenders.go`): the module adapts it onto
  `api.PostContributor`, the create handlers run it INSIDE the post's
  transaction, and the repository takes the hook as `PostAfterCreate`. That is
  upstream's `SavePollsToDatabase` — the poll is created with `afterSave`
  semantics, so an invalid payload rolls the post back instead of the composer
  answering 201 for a post whose poll was dropped. The gate is upstream's too:
  `discussion.canStartPoll` for a reply, `forum.canStartPolls` for a new
  discussion, and the contributor asks the discussion-scoped question again
  (`PostPolicy::startPoll` for a post that does not exist yet). The options
  travel as upstream's `[{answer}]` objects; the create route still accepts the
  older flat `answers` spelling, and one parser serves both.

  What IS here, end to end: `POST /api/polls` (`data.relationships.post`), the
  `polls.start` permission (upstream's key, seeded for the member group), the
  `canStartPoll` flag on a post (upstream's `PostPolicy::startPoll`: may start
  polls in the discussion AND may edit the post), the `CreatePollModal` in its
  two modes, the post control, the composer control, the `hasPoll` badge on a
  discussion in the list, and the `canStartPoll` / `canStartPolls` flags on the
  discussion and the forum document that the composer branches on.

**A TAG-scoped `discussion.polls.vote` is not honoured.** Upstream's vote policy
is `$actor->can('polls.vote', $discussion)`, and the tags extension's
`DiscussionPolicy` makes a RESTRICTED tag's own grant answer for the discussion.
This port scopes the vote check to the discussion (the poll-scoped check it
shipped with could never match a discussion grant), but it cannot make a
restricted tag decide: which of a discussion's tags are restricted is the tags
extension's data, and there is no seam for one plugin to read another's
collection. The global grant is what governs voting. A seam — a
`PermissionHandler` the tags plugin could register, which the framework declares
(`plugin.AddPermission`) but the module never wires — is the natural fix.

**A guest gets a live control.** Upstream's `PollState.canSelect` returns true
for an anonymous caller on purpose: the control is offered and the click opens
the login modal. Refusing to render it leaves the reader with a poll they cannot
interact with and no explanation.

### 16d. What `gamification` implements, and what it does not

Upstream's `fof/gamification` is a large extension — votes, ranks, a computed
leaderboard, a rankings page with movement and highlights, a trending sort,
auto-assigned groups, tag-gated voting, podium images and vote notifications.
This port implements the CORE of it and the visible surface around it: the
votes and their two powers, the ranks as resources and as an API, the
leaderboard in upstream's query shape, the `/rankings` page, the rank stack
next to a name, and the discussion list's tally.

**THE PAGE HAD NO DOOR.** `/rankings` existed and nothing linked to it, so
the only way to reach the leaderboard was to type the URL — a page nobody
can find is a page nobody uses, and an operator who turned gamification on
saw no difference from one who never had. The forum bundle now adds a
"Rankings" item to the index sidebar's `navItems`, gated on the SAME
`canViewRankingPage` attribute the page itself branches on, so a member
without the permission is not offered a link that answers 403. Pinned by
the forum smoke's "the leaderboard is reachable from the index sidebar"
flow, which is mutation-checked: remove the nav extension and the flow
fails waiting for the link.

**What the alignment pass changed**, each a disagreement that produced no error:

- the leaderboard's request shape (`filter[metric]`, `filter[period]`,
  `page[offset]`, `page[limit]`, `links.next`, `included` users, id
  `metric:period:position`) and its URL (`/api/leaderboard-entries`, with
  `/api/leaderboard` kept as an alias);
- the two PERMISSIONS upstream keeps apart (`canSeeVotes` for the tally,
  `canSeeVoters` for the names — this port had one key for both), and the
  admin grid's own spellings (`discussion.votePosts` and friends), without
  which every gamification checkbox in the permission grid granted nothing;
- the DISCUSSION's five vote attributes, which the list renders;
- the `points` attribute on a user, and `ranks` as a RELATIONSHIP whose
  resources travel in `included`.

**Not ported**, and each is a surface of its own:

- **`meta.standing`** ("Find me") and **`meta.highlights`** (biggest climber,
  most consistent, new face): both compare against a PREVIOUS window, and this
  port keeps no historical ranking to compare with;
- **`movement`** on an entry — always `null`, which is what upstream itself
  sends for all-time;
- **the podium images** (`fof-gamification.topimage{1,2,3}` and their upload
  routes);
- **`filter[rankable]`, the excluded users/groups and hidden suspended
  accounts**: upstream's rankings page lists `users` filtered by eligibility;
  this port's page reads the leaderboard resource instead, so eligibility has
  no consumer;
- **tag-gated voting** (upstream's `EnabledTags`/`TagGate`): voting on only
  the tags an operator chose. The same seam as the polls' tag-scoped vote
  (§16c) is what it needs;
- **auto-assigned groups** by points, **the trending/hotness sort**, **the
  likes→votes conversion command**, and the three resync commands;
- **vote notifications**: upstream notifies the post's author, gated on the
  author's own per-direction GROUP permissions (`discussion.upvote_notifications`,
  `discussion.downvote_notifications`) as well as their personal preference, and
  it stores the vote's direction in the notification's `data` column, which this
  port's inbox does not have. Half of that — a checkbox that only some votes
  honour — is worse than its absence;
- **the voters modal**: `seeVoters` is served and the `upvotes`/`downvotes`
  relationships exist, but the SPA has no "View voters" control, so the flag has
  no reader yet;
- **the rank editor page** (§10a).

## 16a. The endpoints the admin and forum call that are not routed

The reused Flarum frontend calls a fixed set of endpoints, and an
unrouted path does not answer 404: the SPA catch-all answers it with
`index.html` and a 200, which the request helper then tries to parse as
data. Every path the frontend calls therefore has to exist, or the
affordance that calls it has to be absent.

An audit of every path the vendored frontend builds against upstream's
`Api/routes.php` and `Forum/routes.php` found four groups.

### Routed now, because the settings existed and nothing could write them

The Appearance page's five uploads — `POST`/`DELETE` on `/logo`,
`/logo-dark-mode`, `/email-logo`, `/favicon` and `/app-icon`. The
settings they write (`logo_path` and friends) were already read into
the forum document's `logoUrl`, `faviconUrl` and so on, so without the
routes an administrator could see the buttons, upload a file, and get a
404 — and the logo could never change. The bytes live in PocketBase's
filesystem under `forum_assets/`, and are served at
`{basePath}/branding/{name}`: NOT under `/assets/`, which is the BUILT
BUNDLE tree, and not at PocketBase's native `/api/files/...` URL,
which lives at the listener root the forum does not own. Pinned by
`assets_test.go`.

### Removed, because the forum cannot honour them

- **the login modal's "Forgot password?" link** and the **settings
  page's "Change password" button**. Both open a form that posts to
  `/forgot`, and the forum has no such endpoint: registration, email
  verification and password reset stay with the host's auth layer.
  PocketBase owns the reset flow, and it is not callable from Go, so
  the alternative would be a second implementation of it. The Memos
  SPA's account settings change the password, and they are the same
  account.
- **the security page's "Log out everywhere"**. It posts to
  `/global-logout`, which cannot be implemented: a PocketBase auth
  token is a STATELESS JWT, so there is no session row to terminate,
  and the only way to invalidate every token is to rotate the
  account's `tokenKey` — a reserved auth field the forum must never
  write.

  The "terminate all other sessions" button beside it is left in
  place and is ALWAYS DISABLED, because the session list holds only the
  current session (deviation 12): `hasOtherActiveSessions()` is false,
  so the button is inert rather than broken.

### Not reachable, so not routes

- **`/register`** — the sign-up link is behind `allowSignUp`, which the
  forum document sets to false.
- the queue, announcements, mail-test, bounce and webhook routes — the
  admin payload reports `queueDriver: "sync"`,
  `announcementsDisabled: true` and `canReceiveWebhooks: false`, so the
  widgets that call them never render.
- `/extension-bisect`, `/extensions/abandoned/sync`, `/system-info`,
  `/sessions` (admin) and `/opensearch/suggestions` — one-shot admin
  commands whose buttons are reachable but whose answers are an empty
  204 or a count. They are inert in this port; a click reports
  nothing rather than failing a save.

### Tracked, not implemented

- **mark-as-read** (`POST /discussions/read`). The forum's "Mark all as
  read" button and the discussion list's scroll handler both call it,
  and the server tracks no read state at all: there is no
  `lastReadPostNumber` and no per-discussion unread count. Implementing
  it is a subsystem (a `discussion_user` table, a `marked_all_as_read_at`
  column, the unread counts, and the read-state filters), not a route.

### The notification kinds that are allowed but never produced

The `forum_notifications` collection allows `postLiked`,
`discussionTagged`, `mentionedInPost` and `commentOnPost`, and the
Mentions plugin widens it with `userMentioned`. Only `postLiked` and
`userMentioned` are ever written: `discussionTagged`,
`mentionedInPost` and `commentOnPost` are values the collection
accepts and nothing produces, and upstream's own names for the mention
kinds are `userMentioned` / `postMentioned` / `groupMentioned` —
`mentionedInPost` is not one of them. The three unused values are
therefore **dead**: a kind in the schema that no writer emits is a row
that cannot exist.

**The `postLiked` kind had no frontend component.** The server produced
it and the SPA looked its component up by `contentType` and found
none, so the notification rendered as an EMPTY ROW while the unread
badge still counted it — the exact symptom deviation 15 warns about.
The likes bundle now registers `PostLikedNotification`, and the
`post` relationship and `excerpt` attribute the component reads.

## 17. The frontend build needs npm's legacy peer resolver

The upstream monorepo is a Yarn workspace with hoisting assumptions
that npm's strict resolver rejects. The build therefore runs with
`npm install --legacy-peer-deps`. This is a build-time detail with no
effect on the shipped bundle.

## 18. The Sitemap plugin's set URL, cache and content rules

The forum serves upstream `fof/sitemap`'s documents: an index at
`<basePath>/sitemap.xml`, one `<urlset>` per 50000 URLs, and a generated
`<basePath>/robots.txt` that names the index. Four things differ from upstream,
and three of them are forced by the host rather than chosen.

**The set URL is `/sitemap/<n>.xml`, not `/sitemap-<n>.xml`.** Upstream registers
`/sitemap-{id:\d+}.xml`, which is a wildcard in the MIDDLE of a path segment. Go's
`http.ServeMux` refuses that pattern at registration time — measured:

```
panic: parsing "GET /forum/sitemap-{id}.xml": at offset 11: bad wildcard segment (must start with '{')
```

— and a panic at mount takes the process down, so the pattern cannot be carried
over even as a compatibility alias. Only the index names the sets, so nothing a
crawler stores depends on the spelling: `/sitemap.xml` and `/robots.txt` are the
two URLs an operator registers, and both are upstream's.

**The cached mode lives in memory, and its "frequency" is a max age.** Upstream
writes `sitemap-N.xml` files through a filesystem disk, publishes the index last,
prunes surplus sets under a renewable cache lock, and drives the build from a
console command and the scheduler; a queued deploy can even build off-request.
This port has one binary, so the cached snapshot is an in-memory pointer that is
replaced whole: nothing to prune, nothing to publish atomically, no lease to
renew. The refresh is a **plugin-declared cron job** — `plugin.CronTask`, which
the module installs on PocketBase's own scheduler as `fof-sitemap:rebuild` — that
fires every ten minutes and rebuilds only when the snapshot is older than
`fof-sitemap.frequency` (hourly / 12 h / daily). The tick is a check, so an idle
instance spends one settings read on it.

The `frequency` setting therefore still means "rebuild when older than this"
rather than "run the scheduler at this cadence", and two paths honour it: the job
(ahead of traffic) and the request that finds a stale snapshot (the bootstrap — a
process that just started has no snapshot, and only a request knows the origin
and mount path the absolute URLs are built from).
`DELETE /api/fof-sitemap/build` (plus the POST twin the frontend needs) rebuilds
on demand.

**What is published is what a GUEST can open.** Upstream asks
`whereVisibleTo(new Guest())` of Eloquent scopes. This port has no per-model
scope, so the plugin asks the same question through the permission service, with
the guest actor: a forum whose guest group cannot `viewForum` publishes only its
front door, a discussion with `state = "hidden"` is skipped (the repository's own
listing excludes exactly that value; `forum_posts` has an `is_hidden` COLUMN, and
reading that name on a discussion matches every row), and a restricted tag is
skipped because its page asks for a scoped permission a crawler does not hold. A
hidden tag IS listed, as upstream lists it: hidden means "not on the
all-discussions page", not "private".

**`fof/pages` and `riskyPerformanceImprovements` are not ported.** There is no
pages extension here, so upstream's `Page` resource has no counterpart and is
omitted rather than stubbed. `riskyPerformanceImprovements` trims the SELECT list
of upstream's Eloquent queries for very large forums; this port's queries select
what they need, so the switch is not DECLARED — a declared-but-unread setting is
a control that changes nothing.

Two smaller additions: `robots.txt` also disallows `/_` and `/_/`, because riff's
PocketBase dashboard lives on the host root rather than inside the forum; and the
plugin's own routes are served under the forum's mount path (`/forum/sitemap.xml`,
`/forum/robots.txt`) like every other module surface, so an operator who wants
`https://host/robots.txt` to point at them forwards those two paths at the proxy
(the `Caddyfile` variants already forward `/forum/*` verbatim).

## 19. The queue: what the admin panel sees, and what it does not

Upstream's queue is a Laravel queue behind `QueueServiceProvider`: a driver
(`sync`, `database`, or an extension's Redis/Horizon), a worker process, a
scheduler, and four admin surfaces — the driver's own settings on the Advanced
page, a pause switch per queue, a dashboard widget with pending / reserved /
failed counts, and a failed-jobs modal with retry and delete.

**The engine here is `pb/jobs`** (one embedded Backlite queue over PocketBase's
SQLite), and the admin panel now reads it instead of a hardcoded `sync`. Four
queues — `email`, `webhook`, `memo_links`, `motion_media` — are the four task
kinds; the names are what `knownQueues` publishes, and the pause is per queue.

What the panel gets, in upstream's vocabulary:

* `queueDriver: "backlite"`. It is NOT `sync` (which is upstream's "jobs run
  inline, there is no worker" and hid the whole widget) and not `database`
  (which would render Laravel's `database-queue.retries` form and write settings
  nothing reads). An unknown name renders the custom-driver tile — "provided by
  an extension" — plus the pause switches, which is the truth: the engine is
  this port's own.
* `knownQueues` (the four names), `pausedQueues` (the stored pause set), and
  `schedulerStatus`.
* `GET /api/queue/stats`, `GET /api/queue/failed`,
  `POST /api/queue/failed/retry`, `POST /api/queue/failed/{id}/retry`,
  `DELETE /api/queue/failed/{id}` (+ the POST twin the frontend's method rewrite
  needs) and `POST /api/queue/pause`. All administrator-only, like upstream's.

**The pause is PERSISTED, which upstream's is not.** Upstream keeps it in its
cache, so a restart resumes everything. A paused mail queue that resumed itself
because the operator redeployed is exactly the surprise a pause exists to
prevent, so the set lives in a setting (`queue_paused`) and the module's mount
replays it into the dispatcher once at boot. Resuming clears the held tasks'
`wait_until`, so it is immediate rather than "within a minute".

**Not ported, deliberately:**

* The `sync` driver. There is one dispatcher and it is durable; a switch to
  "run everything inline" would be a second code path nothing uses.
* `queue:work` / `queue:listen` / `queue:restart` and the scheduled
  `queue:work` tick. The workers are goroutines in this process, started on
  `OnServe` and stopped on `OnBootstrapClear`; a restart is a process restart,
  and Backlite's claim-and-release (`ReleaseAfter`) is what recovers a task whose
  worker died with the process.
* `database-queue.retries` / `.memory`. Each task declares its own attempt budget
  in its `Config()`, and the dashboard widget is the one Backlite ships at
  `/forum/queue` (administrator-only) — upstream's widget here is a summary of
  the same rows, not a replacement for it.
* `schedule:run` and its `schedulerStatus`. PocketBase's own cron is the
  scheduler (`app.Cron()`), and while it exposes a job's id and expression it
  records no last-run time — so the field is published as `never-run` rather than
  invented. The vendored admin application types it and never renders it.
* A custom-driver registry. `pb/jobs` is the only driver, and the wire above is
  what an extension would publish if it ever replaced it.

**The failed list is this port's shape, read through Backlite's tables.**
`name` is the queue (the payload carries no class name — the queue IS the task
kind), `connection` is always `backlite`, `failed_at` is the row's last execution
in RFC 3339, and `exception` is Backlite's error text. A retry reads the payload
back out of the retained row and re-queues the SAME task, so a task whose body
was not retained answers 422 rather than being replayed empty.


### 16d-bis. Three wire-contract faults that made the extension UIs unreachable

While aligning the polls UI, three faults surfaced that had nothing to do with
polls — and each one alone was enough to hide the like button, the poll and
every post body.

**`contentType` carried the SOURCE FORMAT, not the post's KIND.** The post
resource published `contentType: text/html` (the `content_type` column) where
upstream publishes `$post->type` (`comment`). The frontend uses it as a KEY:
`app.postComponents[post.contentType()]` in `PostType.tsx`, and
`contentType() === 'comment'` in `PostControls`, the discussion list's excerpt,
`PostPreview` and `flarum/likes`. With `text/html` in it, the lookup missed and
`PostType` rendered NOTHING: **every post rendered as an empty article** —
avatar, header, and no body — and everything gated on the same string was
silently off. The source format now travels as `sourceFormat`.

**An absent date was the empty string rather than `null`.** `timestamp()`
rendered a zero time as `""`, and the frontend transforms it with
`Model.transformDate`, which is `value != null ? new Date(value) : value` — so
`""` became `new Date("")`, an INVALID DATE OBJECT. Invalid Date is an object,
and objects are truthy, so `isHidden()` (which is `!!hiddenAt`) was TRUE for
every post and every discussion: the hide control never rendered (the
delete/restore branch took over) and every content extension gated on
`!post.isHidden()` drew nothing — the poll among them. `null` short-circuits the
transform.

**`PostPoll` destructured its ATTRS from a function component's argument.** A
Mithril function component is called with the VNODE (`m(PostPoll, { poll })`
becomes `PostPoll(vnode)`), so `function PostPoll({ poll, post })` bound
`undefined` to both and the first `poll.hasEnded()` threw. A throw inside a
component is not contained: the whole post subtree failed, so the page showed
the post's header and nothing else. `PostPoll` now reads `vnode.attrs` and holds
a boundary around the render, so a fault costs the POLL rather than the
conversation.

And in the create dialog itself, two wiring faults are worth naming because both
render as "the form is broken":

* a `disabled` confirm button is DERIVED state — only as fresh as the last
  redraw — and a completed form kept its button dead. The form now validates ON
  SUBMIT and shows upstream's `include_question` / `min` messages;
* the values are read from the DOM at submit. A controlled input can lose a
  keystroke to a re-render, and a dialog that refuses a poll the reader has
  filled in is indistinguishable from one that is broken.

Pinned by `TestForum_PostContentTypeIsThePostKind` (the wire contract) and by
the browser flow `member: a poll is created from the post control`, which drives
the control, the dialog and the save and then asks the API what landed.

### 16e. An extension's own catalogue is not optional

**A `trans()` call resolves against the translations the shell has ADDED**, and
the shell adds two: the core's catalogue (`core.yml` + `validation.yml`) and the
ACTIVE locale's. Neither carries an extension's namespace — upstream's
`flarum-lock`, `flarum-sticky`, `flarum-suspend` and `flarum-likes` catalogues
are separate files that each extension ships.

This port vendored no extension catalogue, so:

* the lock and sticky badges read their raw key as the button LABEL;
* the suspend dialog's field labels were keys
  (`flarum-suspend.forum.suspend_user.reason`);
* the likes notification read its key, and its grid row worked around the gap by
  carrying plain English in the JS (which meant the row stayed English in a
  forum a language pack had translated);
* `polls` was the one extension that DID ship one, which is why it was the only
  one whose labels rendered.

**The failure is invisible to every other layer.** The routes answered, the
bundles loaded and ran, the markup was in the DOM. Only a human reading the
screen saw keys — and a missing translation is not an error to `trans()`: it
returns the key, so the console stays clean.

The fix is the mechanism `polls` already had, applied to the four:

1. `pb/flarum/plugins/<name>/locale/flarum-<name>.yml` — the keys the port's
   bundle actually names (not upstream's full catalogue: a key for a surface
   that does not exist is a key nothing reads);
2. `pb/flarum/plugins/<name>/build-locale.cjs` — the core's shared
   `locale-compile.cjs`, which flattens, resolves `=>` references and writes
   `dist/forum-en.js`;
3. `Locale: "plugins/<name>/forum-en.js"` in the Go plugin's `AssetBundle`, so
   the shell loads it before the bundle that renders it;
4. `scripts/build_flarum_spa.sh` compiles and stages it (the hook already
   existed for `polls`).

`TestFrontendBundles_EveryPluginWithLabelsShipsItsCatalogue` pins the embedding
and the `<script>` tag, and
`TestFrontendBundles_TheCatalogueCoversTheKeysTheBundleUses` reads every
`flarum-<plugin>.forum.…` literal out of the bundle's SOURCE and requires it in
the compiled catalogue — because a catalogue that is present but missing ONE key
leaves that one label raw, and nothing else fails.

**Two details a later change must not undo.** The `=>` references resolve
against the plugin's OWN file (that is what makes the rule single and testable),
so a cross-file reference such as upstream's `=> core.ref.save_changes` fails the
build rather than rendering — write the core catalogue's text out instead
(`submit_button: Save Changes`). And the keys are complete literals, never
assembled from a prefix (`'flarum-lock.forum.discussion_controls.' + (…)`): a
concatenated key cannot be grepped for and nothing can check its half, which is
exactly how a raw key reaches the screen unnoticed. Both lock and sticky were
written that way and are now literal.

### 16f. The suspend notice, and what each of the four still lacks

`flarum/suspend` gives a suspended account a `SuspensionInfoModal` on boot (its
`checkForSuspension()`), and this port now does the same: the reason, the
message and the end date are published on the account's OWN record (the user
resource carries them only to its owner), so the notice needs no request. It is
shown once per suspension, keyed on the end date — a NEW suspension ends at a
different time, so it is a new notice, while a reload shows nothing.

Not ported from the four, and each is a surface rather than a label:

* `flarum/likes`' **"liked by" line**, its **likers modal**
  (`Users Who Like This`) and its **profile tab**. The line reads
  `post.likes()` and needs the user RESOURCES in the store, so it means a
  default include of a relation whose size is unbounded per post — a query cost
  on every listing for a line under every post. The button, the count and the
  notification are here.
* `flarum/lock`'s and `flarum/sticky`'s **`post_stream` event posts** ("X locked
  the discussion") and their **notifications**: this port records no lock/sticky
  event in the stream, so there is nothing to render.
* `flarum/suspend`'s **suspension notifications** (`userSuspended` /
  `userUnsuspended`): the server sends neither, and registering a component for
  a notification that never arrives is the dead-tag problem in another form.
* the **admin settings** each extension offers (sticky's pinning switches,
  likes' `like_own_post`), which are server-side settings this port reads
  directly; `sitemap` and `gamification` are the plugins that publish admin
  settings, and they do it through the payload.

### 16g. What `nicknames` implements, and what it does not

`flarum/nicknames` is ported: an account carries a nickname, and when the
operator chooses the "nickname" display-name driver on the Basics page that
nickname is the name the forum shows.

**THE DRIVER IS THE WHOLE EXTENSION.** Upstream's `NicknameDriver` is four
lines — the nickname, or the username when there is none; the link-syntax
characters stripped; a zero-width space after every dot — and everything else
is the column's business. The two sanitisations are about EMAIL: an email
client may render a display name as a hyperlink around `[]()<>`, and it
auto-links a dotted string as a domain name, which the zero-width space
(U+200B) prevents.

**THE COLUMN IS THE PROFILE'S `display_name`, NOT A NEW ONE.** Upstream's
`users` table IS its profile table; here the two are separate (see
`shared-users.md`) and the shared collection is read-only to the forum. The
profile table already carries a display-name override, and the nickname IS
that column under the nickname driver — so no column is added, and the two
features share one field rather than shadowing each other.

**THE DRIVER IS ON THE BASICS PAGE, BECAUSE THE SERVER ANNOUNCES IT.** The
admin payload builds `displayNameDrivers` from the registry, and the page
renders its select only when that list holds more than one driver. The
option's label comes from the extension's own admin bundle, which extends
`BasicsPage.driverLocale` — the vendored table falls back to the identifier,
so an unlabelled option reads lower-case `nickname`.

**THE WRITE IS REFUSED WHILE THE DRIVER IS OFF.** A nickname stored
invisibly would appear as a display name the moment the operator switched
the driver on, which is a change nobody asked for. Upstream's admin page
warns instead; the write is the stricter half.

Not ported:

* **`ConvertLegacyUsernamesCommand`** (upstream's console command that copies
  the old usernames into the nickname column). The forum's own accounts were
  never migrated from a Flarum v1 install, and a command that rewrites every
  account's nickname is not something to add by reflex.
* **The `flarum-audit` integration** (upstream records a nickname change in
  the audit log). The forum has no audit extension.
* **The sign-up form's nickname field** (upstream's `SignUpModal` extension
  and the `set_on_registration` / `random_username` switches that drive it).
  The forum's sign-up is switched off — the forum document sets `allowSignUp`
  to false — so the form is unreachable, and a control nobody can reach is a
  control that cannot be tested. The switches are therefore NOT declared
  either: a declared setting nothing reads is the "a control that changes
  nothing" failure, and `settings_contract_test.go` fails the build on it.
* **The random-username generator** (`RandomUsernameGenerator`), which is the
  sign-up form's business for the same reason.
* **`app.translator.trans()` in the ADMIN bundle.** The shell loads an
  extension's catalogue for the FORUM app only (`Module.scriptURLs` emits
  `bundle.Locale`, which is `forum-en.js`, for both frontends) and the core's
  `admin-en.js` carries only `core.*` keys — so an admin bundle's `trans()`
  renders its raw key. The admin labels are therefore plain strings, the same
  convention the tags and sitemap extensions follow.
