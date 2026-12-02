#!/usr/bin/env node
//
// The headless-browser smoke for the forum and the wiki.
//
// WHY THIS EXISTS. Every serious defect in the forum port's recent history was
// invisible to both the Go suite and the frontend's Jest suite, because the
// Flarum SPA reports *nothing* when the backend does not meet it:
//
//   - an attribute it reads comes back `undefined`, so the control does not
//     render (the tag picker had no confirm button; the tag modal's parent
//     select was hidden; `isLiked` was never registered);
//   - a route it calls does not exist, and the SPA catch-all answers the shell
//     with a 200, which the store parses and turns into `null`;
//   - a lazy core chunk is never fetched, so `this.sortable` is undefined and
//     the drag handler returns early — with a clean console and no failed request.
//
// So this drives a real browser against a real instance, through the flows
// that have actually broken. It is not a tour of the app.
//
// USAGE
//
//   node scripts/smoke/forum_smoke.mjs            # boots its own throwaway instance
//   RIFF_SMOKE_BASE_URL=http://host:port \
//   RIFF_SMOKE_ADMIN_EMAIL=… RIFF_SMOKE_ADMIN_PASSWORD=… \
//     node scripts/smoke/forum_smoke.mjs          # uses a running instance
//
// Environment: RIFF_SMOKE_BASE_URL, RIFF_SMOKE_ADMIN_EMAIL / _PASSWORD (required
// with BASE_URL), RIFF_SMOKE_BINARY (default ./riff), RIFF_SMOKE_DATA_DIR,
// RIFF_SMOKE_PORT (default 18099), RIFF_SMOKE_TIMEOUT (ms per step, default
// 15000), PLAYWRIGHT_CHROMIUM_EXECUTABLE, RIFF_SMOKE_HEADLESS=0.
//
// Exit code 0 only when every flow passed.

import { createRequire } from 'node:module';
import { spawn } from 'node:child_process';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import process from 'node:process';

const require = createRequire(import.meta.url);

const TIMEOUT = Number(process.env.RIFF_SMOKE_TIMEOUT || 15000);
const HEADLESS = process.env.RIFF_SMOKE_HEADLESS !== '0';
const RUN_ID = Date.now().toString(36);
const BINARY = process.env.RIFF_SMOKE_BINARY || './riff';
const PORT = process.env.RIFF_SMOKE_PORT || '18099';
const DEBUG = process.env.RIFF_SMOKE_DEBUG === '1';
const ONLY = process.env.RIFF_SMOKE_ONLY || '';

/** The instance every helper talks to. Set once in `main`. */
let baseUrl = '';

/** One entry per flow: `{name, ok, error?}`. */
const results = [];

/**
 * Load playwright.
 *
 * `playwright` is what this directory's package.json installs; `playwright-core`
 * is accepted too, because a developer machine may only have a browser build and
 * the core package. `PLAYWRIGHT_CHROMIUM_EXECUTABLE` names the browser itself.
 */
function loadPlaywright() {
  // An explicit path (or package name) wins: a machine may carry a cached
  // chromium and a playwright-core under an unrelated node_modules.
  if (process.env.RIFF_SMOKE_PLAYWRIGHT) return require(process.env.RIFF_SMOKE_PLAYWRIGHT);

  for (const id of ['playwright', 'playwright-core']) {
    try {
      return require(id);
    } catch {
      // try the next one
    }
  }

  throw new Error(
    'playwright is not installed: run `npm install` in scripts/smoke and ' +
      '`npx playwright install --with-deps chromium`, or set PLAYWRIGHT_CHROMIUM_EXECUTABLE.'
  );
}

/** Log a line with the smoke's prefix. */
function log(message) {
  process.stdout.write(`[smoke] ${message}\n`);
}

/** A unique suffix, so repeated runs against one instance do not collide. */
function unique(base) {
  return `${base} ${RUN_ID}`;
}

/** Sleep. */
function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/**
 * A JSON fetch helper.
 *
 * The body is read as TEXT first: an unrouted path answers the SPA shell with a
 * 200 and an HTML body, and `JSON.parse` on that has to fail with the status and
 * the start of the body, not with `Unexpected token <`.
 */
async function api(pathname, { method = 'GET', token, body } = {}) {
  const response = await fetch(`${baseUrl}${pathname}`, {
    method,
    headers: {
      ...(body ? { 'Content-Type': 'application/json' } : {}),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
  });

  const text = await response.text();

  let json = null;
  try {
    json = text ? JSON.parse(text) : null;
  } catch {
    throw new Error(`${method} ${pathname} answered ${response.status} with a non-JSON body: ${text.slice(0, 200)}`);
  }

  if (!response.ok) {
    throw new Error(`${method} ${pathname} answered ${response.status}: ${text.slice(0, 400)}`);
  }

  return json;
}

/**
 * A text fetch helper.
 *
 * It is for the SHELL, whose boot payload is embedded in the markup: the
 * admin application reads `app.data.settings` from there, and there is no
 * `GET /api/settings` to ask instead.
 */
async function fetchText(pathname, { token } = {}) {
  const response = await fetch(pathname.startsWith('http') ? pathname : `${baseUrl}${pathname}`, {
    headers: token ? { Authorization: `Bearer ${token}` } : {},
  });

  const text = await response.text();

  if (!response.ok) {
    throw new Error(`GET ${pathname} answered ${response.status}: ${text.slice(0, 400)}`);
  }

  return text;
}

/**
 * Boot a throwaway instance, and return it with a way to stop it.
 *
 * The FIRST superuser is created through PocketBase's own installer token: a
 * fresh instance prints `…/_/#/pbinstall/<token>` to stdout, and that token is a
 * superuser auth token for 30 minutes, so it can create a real account over
 * HTTP. That keeps this script self-contained — no Go seeder, no second boot.
 */
async function bootInstance() {
  const dataDir = process.env.RIFF_SMOKE_DATA_DIR || (await mkdtemp(path.join(tmpdir(), 'riff-smoke-')));
  const owned = !process.env.RIFF_SMOKE_DATA_DIR;

  // A port already in use is not a slow boot: the health probe would answer from
  // the OTHER instance, and the run would then fail somewhere confusing (a
  // superuser created on one instance, authenticated against another).
  try {
    const inUse = await fetch(`http://127.0.0.1:${PORT}/api/health`);
    if (inUse.ok) throw new Error(`port ${PORT} is already serving an instance; set RIFF_SMOKE_PORT`);
  } catch (error) {
    if (!String(error).includes('already serving')) {
      // nothing listening: expected
    } else {
      throw error;
    }
  }

  log(`booting ${BINARY} serve --dir ${dataDir} --http 127.0.0.1:${PORT}`);

  const child = spawn(BINARY, ['serve', '--dir', dataDir, '--http', `127.0.0.1:${PORT}`], {
    stdio: ['ignore', 'pipe', 'pipe'],
  });

  let output = '';
  const collect = (chunk) => {
    output += chunk.toString();
  };

  child.stdout.on('data', collect);
  child.stderr.on('data', collect);

  const deadline = Date.now() + TIMEOUT * 4;
  let installToken = null;
  let healthy = false;

  while (Date.now() < deadline) {
    const match = /pbinstall\/([A-Za-z0-9._-]+)/.exec(output);
    if (match) installToken = match[1];

    if (!healthy) {
      try {
        healthy = (await fetch(`http://127.0.0.1:${PORT}/api/health`)).ok;
      } catch {
        // not listening yet
      }
    }

    if (healthy && installToken) break;

    await sleep(250);
  }

  if (!healthy) {
    child.kill('SIGKILL');
    throw new Error(`the instance did not become healthy. Output:\n${output.slice(-2000)}`);
  }

  return {
    installToken,
    output: () => output,
    async stop() {
      child.kill('SIGTERM');
      await sleep(500);
      if (child.exitCode === null) child.kill('SIGKILL');
      if (owned) await rm(dataDir, { recursive: true, force: true });
    },
  };
}

/**
 * Create the administrator the flows sign in as, and return its auth token.
 *
 * With RIFF_SMOKE_BASE_URL the administrator is the caller's, and is only
 * authenticated.
 */
async function authenticate(instance) {
  const email = process.env.RIFF_SMOKE_ADMIN_EMAIL || `smoke-${RUN_ID}@example.com`;
  const password = process.env.RIFF_SMOKE_ADMIN_PASSWORD || `smoke-${RUN_ID}-passw0rd`;

  if (instance?.installToken) {
    await api('/api/collections/_superusers/records', {
      method: 'POST',
      token: instance.installToken,
      body: { email, password, passwordConfirm: password },
    });
  }

  const session = await api('/api/collections/_superusers/auth-with-password', {
    method: 'POST',
    body: { identity: email, password },
  });

  return { email, password, token: session.token };
}

/**
 * Create a MEMBER account and sign it in.
 *
 * The authoring flows run as a member, because that is who authoring is for: the
 * author columns are relations to the shared `users` collection, so a PocketBase
 * superuser has no forum profile to stamp (the server refuses with a 403 saying
 * exactly that). Using a member also exercises the permission path a real
 * reader takes rather than an administrator's bypass.
 */
async function createMember(suffix = '') {
  // The suffix is for a flow that needs an account of its OWN: the host's
  // `users.username` is unique, so every member a run creates has to be
  // told apart from the others.
  const tag = suffix ? `${suffix}_${RUN_ID}` : `${RUN_ID}`;
  const email = `smoke-member-${tag}@example.com`;
  const password = `smoke-${RUN_ID}-passw0rd`;
  const username = `smoke_${tag}`;

  const created = await api('/api/collections/users/records', {
    method: 'POST',
    // The host's `users.username` is 3-30 chars of `[a-z0-9_]`, so the run id's
    // base36 characters are joined with an underscore, never a hyphen.
    body: { email, password, passwordConfirm: password, username },
  });

  const session = await api('/api/collections/users/auth-with-password', {
    method: 'POST',
    body: { identity: email, password },
  });

  // The id is the account's: a flow that writes to the account's own
  // resource needs it, and the token alone does not carry it.
  return { email, token: session.token, id: created.id, username };
}

/** Create a tag through the forum API, and return its resource. */
async function createTag(auth, attributes) {
  const document = await api('/forum/api/tags', {
    method: 'POST',
    token: auth.token,
    body: { data: { type: 'tags', attributes } },
  });

  return document.data;
}

/** Read every tag the forum serves, flattened to what the assertions need. */
async function listTags(auth) {
  const document = await api('/forum/api/tags', { token: auth.token });

  return document.data.map((resource) => ({
    id: resource.id,
    name: resource.attributes.name,
    position: resource.attributes.position,
    isChild: resource.attributes.isChild,
    parent: resource.relationships?.parent?.data?.id ?? null,
  }));
}

/**
 * Read the forum's settings.
 *
 * There is NO `GET /api/settings` — upstream has none, and the settings
 * reach the admin application through the BOOT PAYLOAD the admin shell
 * embeds. So they are read from there, which is the same place the admin
 * app reads them.
 */
async function adminSettings(auth) {
  const html = await fetchText(`${baseUrl}/forum/admin`, { token: auth.token });

  const match = html.match(/<script id="flarum-json-payload" type="application\/json">([\s\S]*?)<\/script>/);
  if (!match) throw new Error('the admin shell carries no boot payload');

  const payload = JSON.parse(match[1]);

  // The admin data is EMBEDDED in the payload — the admin application
  // reads `app.data.settings`, at the TOP level, not under `admin`.
  return payload.settings ?? {};
}

/**
 * Wait for a condition to hold.
 *
 * A save is a request the browser fires and the server answers, so the
 * check has to be a POLL: the page may not have redrawn yet, and the
 * setting is what the NEXT page load reads.
 */
async function waitFor(condition, message, timeout = TIMEOUT) {
  const deadline = Date.now() + timeout;
  let last;

  while (Date.now() < deadline) {
    try {
      if (await condition()) return;
    } catch (error) {
      last = error;
    }

    await new Promise((resolve) => setTimeout(resolve, 250));
  }

  throw new Error(`${message}${last ? ` (${last.message})` : ''}`);
}

/** Find a tag by name, failing with the list when it is absent. */
function tagNamed(tags, name) {
  const tag = tags.find((candidate) => candidate.name === name);

  if (!tag) throw new Error(`the tag "${name}" is not listed: ${tags.map((t) => t.name).join(', ')}`);

  return tag;
}

/**
 * The flows: composer, drag, parent select, home page, branding, notifications,
 * leaderboard, polls.
 *
 * Each receives the page (signed in by cookie) and the auth token, and throws
 * with a message that says what a reader would have seen.
 */
const flows = [
  {
    name: 'composer: a chosen tag reaches the discussion',
    as: 'member',
    async run({ page, admin }) {
      const tagName = unique('Smoke Tag');

      // The tag is SEEDED by the administrator (a member may not create tags) and
      // CHOSEN by the member, which is the ordinary author's path.
      await createTag(admin, { name: tagName, slug: `smoke-tag-${RUN_ID}`, isPrimary: true });

      await page.goto(`${baseUrl}/forum/`, { waitUntil: 'networkidle' });
      await page.locator('.IndexPage-newDiscussion').first().click();

      await page.locator('.DiscussionComposer-title').fill(unique('Smoke discussion'));
      await page.locator('.Composer textarea').first().fill('Posted by the forum smoke.');

      // THE CONFIRM CONTROL IS THE POINT. The picker once had none, so its only
      // exits were the close button and the backdrop — neither calls `onsubmit`
      // — and every selection was discarded.
      await page.locator('.DiscussionComposer-changeTags').first().click();

      const item = page.locator('.TagSelectionModal-button', { hasText: tagName }).first();
      await item.waitFor({ timeout: TIMEOUT });
      await item.click();

      const confirm = page.locator('.TagSelectionModal-actions .Button--primary').first();
      await confirm.waitFor({ timeout: TIMEOUT });

      // The button is disabled until the selection meets the count rules, and the
      // enable happens on the redraw after the click: WAIT for it rather than
      // reading a stale attribute. A timeout here means the rules are wrong, not
      // that the click was lost.
      await page
        .waitForFunction(
          () => {
            const button = document.querySelector('.TagSelectionModal-actions .Button--primary');
            return !!button && !button.disabled;
          },
          undefined,
          { timeout: TIMEOUT }
        )
        .catch(() => {
          throw new Error('the picker never lets a selection that meets the count rules be confirmed');
        });

      await confirm.click();

      // `m.redraw()` in the modal's callback is asynchronous: wait for the header
      // to carry the tag rather than reading it once and racing the redraw.
      await page
        .locator('.DiscussionComposer-changeTags', { hasText: tagName })
        .first()
        .waitFor({ timeout: TIMEOUT })
        .catch(async () => {
          const label = (await page.locator('.DiscussionComposer-changeTags').first().textContent()) || '';
          throw new Error(`the composer did not keep the chosen tag (its label reads "${label}")`);
        });

      await page.locator('.Composer .Button--primary').first().click();
      await page.waitForURL(/\/forum\/d\//, { timeout: TIMEOUT });

      // And the discussion SHOWS it. This is the half an `included` resource with
      // an empty `tags` relationship used to erase: the tag was saved, every
      // payload carried it, and the page rendered an untagged discussion.
      //
      // The label is upstream's `TagLabel` — `TagLabel-text` wrapping the icon
      // and the `TagLabel-name` — and it is a real LINK to the tag's page. The
      // port used to draw its own `.TagsLabel-item` with a colour dot beside
      // the text, and the hero's href was `/t/<slug>` with no `basePath`, so
      // clicking it landed on the index.
      const heroTag = page.locator('.DiscussionHero .TagsLabel .TagLabel', { hasText: tagName }).first();
      await heroTag.waitFor({ timeout: TIMEOUT });

      const heroHref = await heroTag.getAttribute('href');
      if (!heroHref || !heroHref.includes('/t/')) {
        throw new Error(`the hero's tag label is not a link to the tag page: ${JSON.stringify(heroHref)}`);
      }

      if ((await page.locator('.DiscussionHero .TagsLabel .TagLabel-name', { hasText: tagName }).count()) === 0) {
        throw new Error('the tag label carries no TagLabel-name');
      }
    },
  },
  {
    name: 'admin: dragging a primary tag reorders and persists',
    async run({ page, auth }) {
      const first = unique('Smoke Primary A');
      const second = unique('Smoke Primary B');

      await createTag(auth, { name: first, slug: `smoke-a-${RUN_ID}`, isPrimary: true });
      await createTag(auth, { name: second, slug: `smoke-b-${RUN_ID}`, isPrimary: true });

      await page.goto(`${baseUrl}/forum/admin#/extension/riff-tags`, { waitUntil: 'networkidle' });

      const items = page.locator('.TagList--primary > li');
      const secondItem = items.filter({ hasText: second }).first();
      const firstItem = items.filter({ hasText: first }).first();
      await secondItem.waitFor({ timeout: TIMEOUT });

      const from = await secondItem.boundingBox();
      const to = await firstItem.boundingBox();
      if (!from || !to) throw new Error('the tag list did not render boxes to drag');

      const orderResponse = page.waitForResponse((response) => response.url().includes('/tags/order'), {
        timeout: TIMEOUT,
      });

      // A REAL mouse drag: sortable listens for mousedown/mousemove/mouseup, so a
      // synthetic HTML5 drag never reaches it. This is also the flow that proves
      // the lazily chunked library was actually loaded: without it the list is
      // inert and no request is made at all.
      const x = from.x + from.width / 2;
      await page.mouse.move(x, from.y + from.height / 2);
      await page.mouse.down();
      await sleep(120);
      await page.mouse.move(x, from.y + from.height / 2 - 10, { steps: 5 });
      await page.mouse.move(x, to.y + 4, { steps: 12 });
      await sleep(200);
      await page.mouse.up();

      const response = await orderResponse;
      if (response.status() !== 204) throw new Error(`the reorder should answer 204, got ${response.status()}`);

      await sleep(600);

      const tags = await listTags(auth);
      const a = tagNamed(tags, first);
      const b = tagNamed(tags, second);
      if (!(a.position !== null && b.position !== null && b.position < a.position)) {
        throw new Error(`the drag did not persist: ${first}=${a.position}, ${second}=${b.position}`);
      }

      // And the tree keeps it, rather than snapping back: the server answers 204,
      // so a redraw without the local store update renders the LOADED order.
      const names = await page.locator('.TagList--primary > li .TagListItem-name').allTextContents();
      if (names.indexOf(second) > names.indexOf(first)) {
        throw new Error(`the tree snapped back to the old order: ${names.join(' | ')}`);
      }
    },
  },
  {
    name: 'admin: the tag modal offers a parent, and a child lands in the tree',
    async run({ page, auth }) {
      const primaryName = unique('Smoke Parent');
      const childName = unique('Smoke Child');

      const primary = await createTag(auth, {
        name: primaryName,
        slug: `smoke-parent-${RUN_ID}`,
        isPrimary: true,
      });

      await page.goto(`${baseUrl}/forum/admin#/extension/riff-tags`, { waitUntil: 'networkidle' });

      const primaryItem = page.locator('.TagList--primary > li').filter({ hasText: primaryName }).first();
      await primaryItem.waitFor({ timeout: TIMEOUT });

      // The "+" on a primary tag opens the modal with the parent preselected,
      // and it is VISIBLE without hovering: a hover-only affordance is how "the
      // UI does not accommodate secondary tag creation" looked in the first
      // place, and this control exists to answer it.
      const addChild = primaryItem.locator('.TagListItem-addChild');
      if (!(await addChild.isVisible())) throw new Error('the "add secondary tag" control is not visible until hover');
      await addChild.click();

      // THE PRESENT-BUT-HIDDEN CHECK: the select has to exist for an existing
      // tag. Hiding it on a root left the operator with a drag and nothing else,
      // and "I do not see the parent tag select" looked exactly like a missing
      // feature.
      await page.locator('.Modal-body label', { hasText: 'Parent tag' }).first().waitFor({ timeout: TIMEOUT });

      await page.locator('input[placeholder="Tag name"]').fill(childName);
      await page.locator('.EditTagModal-save').click();

      await page.locator('.Modal').waitFor({ state: 'detached', timeout: TIMEOUT }).catch(() => {});

      // The tree renders children by FILTERING THE STORE on `parent()`, so a
      // child that is not nested here is a child that resolves to no parent.
      await page.locator('.TagListItem-children > li', { hasText: childName }).first().waitFor({ timeout: TIMEOUT });

      const child = tagNamed(await listTags(auth), childName);
      if (!child.isChild || child.parent !== primary.id) {
        throw new Error(`the child is not under its primary: isChild=${child.isChild} parent=${child.parent}`);
      }
    },
  },
  {
    // The "Tags" home-page option must OFFER the taxonomy and, once picked,
    // make the tags page the forum's front page.
    //
    // The option is a PATH: the Basics page stores it in `default_route`,
    // the forum document publishes it as `defaultRoute`, and the application
    // matches it against the routes to decide which one becomes the front
    // page. A path that names no route is a DEAD OPTION — the page offers it,
    // the administrator picks it, and the forum serves the index page with
    // no error anywhere. So the flow checks BOTH halves: the option is
    // offered, and the forum's root then serves the tags page.
    name: 'admin: the tags page can be the forum\'s front page',
    async run({ page, auth }) {
      await page.goto(`${baseUrl}/forum/admin#/basics`, { waitUntil: 'networkidle' });

      // The option is offered on the Basics page, as a radio whose VALUE is
      // the route's path — the value is what the setting stores, so it is
      // the thing to check.
      const option = page.locator('.BasicsPage-homePage input[type="radio"][value="/tags"]');
      await option.waitFor({ timeout: TIMEOUT });

      // Pick it and save.
      await option.check();
      await page.locator('button[type="submit"]', { hasText: 'Save Changes' }).first().click();

      // The setting reached the server.
      await waitFor(async () => {
        const settings = await adminSettings(auth);
        return settings['default_route'] === '/tags';
      }, 'the default_route setting did not become /tags');

      // AND the forum's root now serves the tags page — which is the half a
      // dead path fails at: the option was accepted and the forum still
      // serves the index.
      await page.goto(`${baseUrl}/forum/`, { waitUntil: 'networkidle' });
      await page.locator('.TagsPage-title').first().waitFor({ timeout: TIMEOUT });

      // Put it back, so the next flow starts from the ordinary index.
      await page.goto(`${baseUrl}/forum/admin#/basics`, { waitUntil: 'networkidle' });
      await page.locator('.BasicsPage-homePage input[type="radio"][value="/all"]').check();
      await page.locator('button[type="submit"]', { hasText: 'Save Changes' }).first().click();

      await waitFor(async () => {
        const settings = await adminSettings(auth);
        return settings['default_route'] === '/all';
      }, 'the default_route setting did not go back to /all');
    },
  },
  {
    // The homepage's tag list.
    //
    // The taxonomy is navigation, not a page the reader has to know the
    // URL of: the index sidebar carries a "Tags" link, a separator, the
    // POSITIONED tags and a cloud of the unplaced ones.
    //
    // The two halves that a Go test cannot see are the ones that break:
    // the link's HREF (an empty one renders the name and goes nowhere)
    // and the HERO on the page it opens (a tag page with no title).
    name: 'member: the homepage lists the tags, and one opens its page',
    as: 'member',
    async run({ page, admin }) {
      const primary = unique('Smoke Primary');
      const secondary = unique('Smoke Secondary');

      // The tags are SEEDED by the administrator (a member may not create
      // tags) and READ by the member — the list is the member's.
      await createTag(admin, { name: primary, slug: `smoke-p-${RUN_ID}`, isPrimary: true, position: 0 });
      await createTag(admin, { name: secondary, slug: `smoke-s-${RUN_ID}`, isPrimary: false });

      await page.goto(`${baseUrl}/forum/`, { waitUntil: 'networkidle' });

      // The link to the taxonomy page.
      const tagsLink = page.locator('.IndexPage-nav a[href$="/tags"]').first();
      await tagsLink.waitFor({ timeout: TIMEOUT });

      // The tags themselves, as LINKS — a name without an href is the
      // failure mode: the sidebar looked right and nothing went anywhere.
      const tagLink = page.locator('.IndexPage-nav a[href*="/t/"]', { hasText: primary }).first();
      await tagLink.waitFor({ timeout: TIMEOUT });

      const href = await tagLink.getAttribute('href');
      if (!href || !href.includes('/t/')) {
        throw new Error(`the tag link has no href: ${JSON.stringify(href)}`);
      }

      // The separator divides the list from the ordinary navigation.
      const separators = await page.locator('.IndexPage-nav .Dropdown-separator').count();
      if (separators < 1) throw new Error('the tag list has no separator');

      // And the link opens the tag's page — with its HERO, which is the
      // other half: a tag page whose hero throws comes up with no title
      // and no count.
      await tagLink.click();
      await page.waitForURL(/\/t\//, { timeout: TIMEOUT });

      await page.locator('.TagHero-title').first().waitFor({ timeout: TIMEOUT });

      const title = await page.locator('.TagHero-title').first().innerText();
      if (!title.includes(primary)) {
        throw new Error(`the tag page does not name its tag: ${JSON.stringify(title)}`);
      }
    },
  },
  {
    // A discussion in the LIST wears its tags the way upstream renders them.
    //
    // The label is a filled pill, not text with a dot beside it:
    //
    //   <span class="TagLabel colored text-contrast--dark" style="--tag-bg: #4B93D1">
    //     <span class="TagLabel-text">…<span class="TagLabel-name">Support</span></span>
    //   </span>
    //
    // and adjacent labels JOIN, so only the outer corners are rounded. Both
    // halves are CSS plus markup, which is why neither a Go test nor a unit
    // test sees them: the classes render and the colours are silently wrong.
    name: 'member: a discussion in the list wears its tags like upstream',
    as: 'member',
    async run({ page, auth, admin }) {
      const tagName = unique('Smoke Pill');
      const slug = `smoke-pill-${RUN_ID}`;

      // The tag is SEEDED by the administrator (a member may not create one).
      const tag = await createTag(admin, { name: tagName, slug, isPrimary: true, position: 0, color: '#4B93D1' });

      // The discussion is AUTHORED by the member: the author columns are
      // relations to the `users` collection, and a PocketBase superuser is
      // not a row there, so authoring as one is refused.
      await api('/forum/api/discussions', {
        method: 'POST',
        token: auth.token,
        body: {
          data: {
            type: 'discussions',
            attributes: { title: unique('Pill discussion'), content: 'Created by the forum smoke.' },
            relationships: { tags: { data: [{ type: 'tags', id: tag.id }] } },
          },
        },
      });

      await page.goto(`${baseUrl}/forum/`, { waitUntil: 'networkidle' });

      const label = page.locator('.DiscussionListItem .TagsLabel .TagLabel', { hasText: tagName }).first();
      await label.waitFor({ timeout: TIMEOUT });

      // Upstream's wrappers, not the port's old `.TagsLabel-item`.
      if ((await label.locator('.TagLabel-text .TagLabel-name', { hasText: tagName }).count()) === 0) {
        throw new Error("the list item tag label has no TagLabel-text > TagLabel-name");
      }

      // The tag's colour is the label's BACKGROUND — the pill. A dot beside
      // the text is the port's old look.
      const style = await label.evaluate((el) => ({
        tagBg: el.style.getPropertyValue('--tag-bg'),
        background: getComputedStyle(el).backgroundColor,
        radius: getComputedStyle(el).borderRadius,
        display: getComputedStyle(el).display,
        weight: getComputedStyle(el).fontWeight,
        hasDot: !!el.querySelector('.TagsLabel-dot'),
      }));

      if (style.hasDot) throw new Error('the label still renders a TagsLabel-dot');
      if (style.tagBg.trim().toLowerCase() !== '#4b93d1') {
        throw new Error(`the label does not carry --tag-bg (got ${JSON.stringify(style.tagBg)})`);
      }
      if (style.background === 'rgba(0, 0, 0, 0)') throw new Error('the label has no background: the colour is not filling it');
      if (style.display !== 'inline-block') throw new Error(`the label is not upstream's inline-block pill (got ${style.display})`);
      if (style.weight !== '600') throw new Error(`the label is not upstream's 600 weight (got ${style.weight})`);
      if (!style.radius.startsWith('4px')) throw new Error(`the label is not rounded (got ${style.radius})`);
    },
  },
  {
    // The inbox row shows the author's DISPLAY NAME, not their login handle.
    //
    // Flarum's translator turns a `user` parameter into the `{username}` the
    // catalogue asks for, and fills it from `displayName()`. A component that
    // passes `user.username()` instead renders the HANDLE — a reader whose
    // display name is "Ada Lovelace" appeared as "adal" — and nothing fails:
    // the row is the right shape with the wrong word in it.
    //
    // The row ALSO needs its `fromUser` to have arrived: `fromUser()` is
    // `store.getById('users', id)` and the store is filled from `included`, so
    // a response without it renders an EMPTY row (the bell showed a blank list
    // beside a correct unread count).
    name: 'member: the inbox row names the author by display name',
    as: 'member',
    async run({ page, auth, admin }) {
      // **THE DISPLAY NAME IS THE NICKNAME ONLY WHEN THAT DRIVER IS ON.**
      //
      // `displayName()` derives from the `display_name_driver` setting, and
      // its default is `username` — so an account whose profile carries a
      // `display_name` still reads as its HANDLE while the driver is off (the
      // nickname extension's rule: a nickname written behind the driver's back
      // would become a name nobody chose). Without this switch the row
      // correctly showed the handle and the flow failed for a reason that is
      // not the defect it pins.
      //
      // Put back to `username` at the end; the next flow manages its own
      // state, but leaving the driver on would change what every later
      // assertion sees.
      await api('/forum/api/settings', {
        method: 'POST',
        token: admin.token,
        body: { display_name_driver: 'nickname' },
      });

      const uniqueNumber = unique('Name');
      const displayName = `Ada ${uniqueNumber}`;

      // The reader is `auth` (the member); the author is a SECOND account,
      // because a like on one's own post notifies nobody.
      const authorEmail = `smoke-author-${RUN_ID}@example.com`;

      const createdUser = await api('/api/collections/users/records', {
        method: 'POST',
        token: admin.token,
        body: {
          email: authorEmail,
          password: 'smoke-password-123',
          passwordConfirm: 'smoke-password-123',
          username: `smokeauth${RUN_ID}`,
        },
      });

      const author = await api('/api/collections/users/auth-with-password', {
        method: 'POST',
        body: { identity: authorEmail, password: 'smoke-password-123' },
      });

      // The second account gets a DISPLAY NAME different from its handle.
      await api('/api/collections/forum_user_profiles/records', {
        method: 'POST',
        token: admin.token,
        body: { user: createdUser.id, display_name: displayName },
      });

      // **THE NOTIFICATION MUST BE A `newPost`, NOT A `postLiked`.** A like is
      // rendered by the LIKES plugin and a reply by the SUBSCRIPTIONS one, and
      // they are different components: asserting on a like's row would test
      // the wrong plugin while looking like it tested this one.
      //
      // So the reader (the member) starts a discussion, FOLLOWS it, and the
      // second account replies. The reader is notified, and the row names the
      // second account.
      const created = await api('/forum/api/discussions', {
        method: 'POST',
        token: auth.token,
        body: {
          data: {
            type: 'discussions',
            attributes: { title: unique('Named author'), content: 'Created by the forum smoke.' },
          },
        },
      });

      const discussionId = created.data.id;

      await api(`/forum/api/discussions/${discussionId}`, {
        method: 'PATCH',
        token: auth.token,
        body: { data: { type: 'discussions', id: discussionId, attributes: { subscription: 'follow' } } },
      });

      await api('/forum/api/posts', {
        method: 'POST',
        token: author.token,
        body: {
          data: {
            type: 'posts',
            attributes: { content: 'A reply from the second account.' },
            relationships: { discussion: { data: { type: 'discussions', id: discussionId } } },
          },
        },
      });

      await page.goto(`${baseUrl}/forum/notifications`, { waitUntil: 'networkidle' });

      const row = page.locator('.Notification .HeaderListItem-content').first();
      await row.waitFor({ timeout: TIMEOUT });

      const text = (await row.innerText()).trim();

      if (!text) throw new Error('the inbox row is empty: its fromUser never arrived');

      if (text.includes(`smokeauth${RUN_ID}`)) {
        throw new Error(`the inbox row shows the login handle instead of the display name: ${JSON.stringify(text)}`);
      }

      if (!text.includes(displayName)) {
        throw new Error(`the inbox row does not name the author by display name: ${JSON.stringify(text)}`);
      }

      // Back to the built-in driver, so the flows after this one see the
      // default display name.
      await api('/forum/api/settings', {
        method: 'POST',
        token: admin.token,
        body: { display_name_driver: 'username' },
      });
    },
  },
  {
    // A group's badge is PAINTED, not just present.
    //
    // **THE BADGE HAS NO TEXT.** `GroupBadge` renders the group's icon over
    // the group's colour and puts the name in a tooltip (upstream's `Badge`
    // renders `icon ? <Icon/> : &nbsp;`), so a group with neither colour nor
    // icon renders an EMPTY chip beside the username. That is exactly what
    // happened: the seeded groups carried a name and nothing else, the
    // payload was valid, the response was a 200 and the console was clean —
    // nothing in the Go suite could see it.
    name: 'admin: a group badge is painted beside the username',
    async run({ page, auth }) {
      const member = await createMember('badge');

      // The administrator group, which upstream seeds with a colour and a
      // glyph (`#B72A2A` / `fas fa-wrench`).
      await api(`/forum/api/users/${member.id}`, {
        method: 'PATCH',
        token: auth.token,
        body: {
          data: {
            type: 'users',
            id: member.id,
            relationships: { groups: { data: [{ type: 'groups', id: 'forumgroupadmin' }] } },
          },
        },
      });

      await page.goto(`${baseUrl}/forum/admin#/users`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(2500);

      // **THE GRID IS A FLAT LIST OF CELLS**, not rows: every cell carries
      // `UserListPage-grid-rowItem`, so a cell cannot be correlated with its
      // neighbours by DOM nesting. Exactly one account on this fresh instance
      // holds the administrator group, so the page carries exactly one badge
      // — and that is what is asserted.
      const badge = page.locator('.Badge');

      const badges = await badge.count();
      if (badges !== 1) {
        throw new Error(`the user grid should carry one group badge, found ${badges}`);
      }

      await badge.first().waitFor({ timeout: TIMEOUT });

      const painted = await badge.evaluate((element) => {
        const style = getComputedStyle(element);
        const glyph = element.querySelector('i');
        return {
          background: style.backgroundColor,
          glyph: glyph ? glyph.className : null,
          label: element.getAttribute('aria-label'),
        };
      });

      // `#B72A2A` is the administrator group's colour; the EMPTY state is a
      // transparent chip, which is what this asserted against before the fix.
      if (painted.background !== 'rgb(183, 42, 42)') {
        throw new Error(`the group badge is painted ${painted.background}, not the group's colour`);
      }
      if (!painted.glyph || !painted.glyph.includes('fa-wrench')) {
        throw new Error(`the group badge has no glyph: ${JSON.stringify(painted.glyph)}`);
      }
      if (painted.label !== 'Admin') {
        throw new Error(`the group badge's accessible name is ${JSON.stringify(painted.label)}`);
      }

      // **AND THE SAME BADGE ABOVE THE USER'S AVATAR ON A POST.**
      //
      // `PostUser` renders `postUser-badges` from the POST's author, whose
      // groups only travel because the discussion and the post stream ask
      // for them (`user.groups`, `firstPost.user.groups`). Without those
      // chains the chip rendered with no colour and no glyph — an empty
      // 16px box beside the avatar.
      const discussion = await api('/forum/api/discussions', {
        method: 'POST',
        token: member.token,
        body: {
          data: {
            type: 'discussions',
            attributes: { title: unique('Smoke badge thread'), content: 'First post' },
          },
        },
      });

      await page.goto(`${baseUrl}/forum/d/${discussion.data.attributes.slug}`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(2500);

      // **THE SELECTOR IS SCOPED TO A POST**, because `ReplyPlaceholder`
      // renders its own `PostUser-badges` for the READER — an unscoped
      // `.Badge` on this page can match the signed-in administrator's chip
      // rather than the author's, and the assertion would pass for the wrong
      // element. `.Post` is the class `AbstractPost` puts on a real post.
      const onPost = page.locator('.Post .PostUser-badges .Badge').first();
      await onPost.waitFor({ timeout: TIMEOUT });

      const paintedOnPost = await onPost.evaluate((element) => ({
        background: getComputedStyle(element).backgroundColor,
        glyph: element.querySelector('i')?.className ?? null,
      }));

      if (paintedOnPost.background !== 'rgb(183, 42, 42)') {
        throw new Error(`the post's author badge is painted ${paintedOnPost.background}, not the group's colour`);
      }
      if (!paintedOnPost.glyph || !paintedOnPost.glyph.includes('fa-wrench')) {
        throw new Error(`the post's author badge has no glyph: ${JSON.stringify(paintedOnPost.glyph)}`);
      }
    },
  },
  {
    // The operator can CHOOSE the driver.
    //
    // The Basics page renders its display-name select only when the server
    // announces MORE THAN ONE driver, and it takes each option's label from
    // its own table. Both halves broke here: the payload named the core's
    // driver alone, so there was no select at all and the extension could
    // never take effect; and an unlabelled option reads lower-case
    // "nickname".
    name: 'admin: the Basics page offers the nickname display-name driver',
    async run({ page, auth }) {
      // From a known state, so the flow does not depend on another's.
      await api('/forum/api/settings', {
        method: 'POST',
        token: auth.token,
        body: { display_name_driver: 'username' },
      });

      await page.goto(`${baseUrl}/forum/admin#/basics`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(2500);

      const select = page.locator('select').filter({ has: page.locator('option[value="nickname"]') });

      if ((await select.count()) === 0) {
        throw new Error('the Basics page offers no nickname driver: the payload announces one driver only, so no select is rendered');
      }

      const labels = await select.locator('option').evaluateAll((options) => options.map((option) => `${option.value}=${option.textContent.trim()}`));

      if (!labels.includes('nickname=Nickname')) {
        throw new Error(`the nickname driver is not labelled: ${labels.join(', ')}`);
      }

      await select.selectOption('nickname');
      await page.locator('button').filter({ hasText: /save changes/i }).first().click();
      await page.waitForTimeout(2500);

      // It STUCK: a reload asks the server again.
      await page.reload({ waitUntil: 'networkidle' });
      await page.waitForTimeout(2500);

      const after = page.locator('select').filter({ has: page.locator('option[value="nickname"]') });

      if ((await after.inputValue()) !== 'nickname') {
        throw new Error(`the chosen driver did not persist: ${await after.inputValue()}`);
      }

      // And the forum agrees.
      const driver = await page.evaluate(() => window.app.data.displayNameDrivers);

      if (!driver.includes('nickname')) throw new Error(`the admin payload lost the driver: ${JSON.stringify(driver)}`);

      // Back to the shipped state, so the next flow starts from it.
      await api('/forum/api/settings', {
        method: 'POST',
        token: auth.token,
        body: { display_name_driver: 'username' },
      });
    },
  },
  {
    // The nickname is the name the forum shows.
    //
    // The extension is a DISPLAY-NAME DRIVER: the nickname is a column,
    // and the driver is what makes it the name every reader sees. So the
    // flow switches the driver on, sets a nickname, and checks that the
    // ACCOUNT'S OWN NAME changed — the whole feature in one assertion.
    //
    // It also checks the gate: with the driver OFF the nickname is
    // refused, because a nickname stored invisibly would appear as a
    // display name the moment the operator switched the driver on.
    name: 'member: the nickname is the name the forum shows',
    as: 'member',
    async run({ page, auth, admin }) {
      const nickname = unique('Smoke Nickname');
      const handle = `smoke${RUN_ID}`;

      // The DRIVER OFF: the nickname is refused.
      const refused = await api(`/forum/api/users/${auth.id}`, {
        method: 'PATCH',
        token: auth.token,
        body: { data: { type: 'users', id: auth.id, attributes: { nickname: nickname } } },
      }).catch((error) => error);

      if (!String(refused).includes('driver')) {
        throw new Error(`a nickname written while the driver is off must be refused: ${String(refused).slice(0, 200)}`);
      }

      // The driver ON.
      await api('/forum/api/settings', {
        method: 'POST',
        token: admin.token,
        body: { display_name_driver: 'nickname' },
      });

      // The nickname, through the account's own update.
      await api(`/forum/api/users/${auth.id}`, {
        method: 'PATCH',
        token: auth.token,
        body: { data: { type: 'users', id: auth.id, attributes: { nickname: nickname } } },
      });

      await page.goto(`${baseUrl}/forum/`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(2000);

      // The forum document carries the driver, and the account's own name
      // is the nickname.
      const state = await page.evaluate(() => ({
        driver: window.app.forum.attribute('displayNameDriver'),
        displayName: window.app.session.user?.displayName(),
        username: window.app.session.user?.username(),
        canEdit: window.app.session.user?.canEditNickname?.(),
      }));

      if (state.driver !== 'nickname') throw new Error(`the driver is not in force: ${state.driver}`);
      if (state.displayName !== nickname) {
        throw new Error(`the account is shown by ${JSON.stringify(state.displayName)}, not its nickname`);
      }
      if (state.username === state.displayName) {
        throw new Error('the nickname was not taken: the account still shows its handle');
      }
      if (!state.canEdit) {
        throw new Error('the account may not edit its own nickname: the member permission is not seeded');
      }

      // The button is offered, and the dialog opens.
      await page.goto(`${baseUrl}/forum/settings`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(2000);

      const button = page.locator('button', { hasText: 'Change nickname' });
      await button.first().waitFor({ timeout: TIMEOUT });

      await button.first().click();
      await page.locator('.NicknameModal').first().waitFor({ timeout: TIMEOUT });

      // **AND THE DIALOG'S SAVE ACTUALLY WRITES.** Opening the dialog only
      // pins that the control exists; the save is a `PATCH /api/users/{id}`
      // carrying `data.attributes.nickname` (rewritten by the frontend into a
      // POST with `X-HTTP-Method-Override`), and a dialog whose submit does
      // nothing is indistinguishable from a working one on the page.
      const renamed = unique('Renamed Nickname');

      const field = page.locator('.NicknameModal input[name=nickname]');
      await field.fill(renamed);
      await page.locator('.NicknameModal button[type=submit]').click();

      // The modal closes on success; a failed save leaves it open.
      await page.locator('.NicknameModal').first().waitFor({ state: 'detached', timeout: TIMEOUT });

      await page.reload({ waitUntil: 'networkidle' });
      await page.waitForTimeout(1500);

      const afterSave = await page.evaluate(() => window.app.session.user?.displayName());

      if (afterSave !== renamed) {
        throw new Error(`the nickname dialog did not save: the account is shown as ${JSON.stringify(afterSave)}, not ${JSON.stringify(renamed)}`);
      }

      // Put the driver back, so the next flow starts from the ordinary
      // forum.
      await api('/forum/api/settings', {
        method: 'POST',
        token: admin.token,
        body: { display_name_driver: 'username' },
      });
    },
  },
  {
    // A nickname is changed from the USER'S PROFILE PAGE.
    //
    // Upstream's `flarum/nicknames` puts the nickname field in the core's
    // `EditUserModal`, and that modal is opened by the pencil in
    // `UserControls` — which is drawn from `user.canEdit()`. Those flags were
    // hardcoded false, so a profile page offered NO edit control at all and a
    // nickname could not be changed there, by anybody, including an
    // administrator.
    //
    // The chain is four links deep and each one is silent when broken: the
    // flag (no pencil), the modal's field (`canEditNickname`), the save
    // (`PATCH` rewritten into a POST with `X-HTTP-Method-Override`), and the
    // display (the driver).
    name: 'admin: a nickname is changed from the user profile page',
    async run({ page, auth }) {
      const member = await createMember('profile');
      const nickname = unique('Profile Nickname');

      // The driver on: the nickname is the display name only with it.
      await api('/forum/api/settings', {
        method: 'POST',
        token: auth.token,
        body: { display_name_driver: 'nickname' },
      });

      // The member's profile, as the ADMINISTRATOR sees it. The route is the
      // account's slug, which is its username.
      await page.goto(`${baseUrl}/forum/u/${member.username}`, { waitUntil: 'networkidle' });
      await page.waitForTimeout(2500);

      const controls = page.locator('.UserCard-controls .Dropdown');
      await controls.waitFor({ timeout: TIMEOUT });

      await controls.locator('.Dropdown-toggle').click();

      const edit = page.locator('.UserCard-controls .Dropdown-menu button', { hasText: 'Edit' });
      await edit.first().waitFor({ timeout: TIMEOUT });
      await edit.first().click();

      const modal = page.locator('.EditUserModal');
      await modal.waitFor({ timeout: TIMEOUT });

      // **THE GROUP CHECKBOXES ARE THE STORE'S MEMORY.** They are built from
      // `app.store.all('groups')`, which only holds groups some payload
      // delivered as RESOURCES. The forum document's `groups` relationship is
      // identifiers only, so before the boot payload carried the resources the
      // dialog rendered its "Groups" section with NO checkbox in it — and an
      // administrator could not grant a group from it.
      const groupCount = await modal.locator('.EditUserModal-groups input[type=checkbox]').count();
      if (groupCount < 2) {
        throw new Error(`the edit dialog offers ${groupCount} group checkbox(es): the group resources are not in the store`);
      }

      // The nickname input is the extension's, and it is the modal's only
      // text field: the credentials belong to the host and are hidden
      // (`canEditCredentials` is false).
      const field = modal.locator('input.FormControl').first();
      await field.fill(nickname);

      await modal.locator('button[type=submit]').click();

      // The modal closes on success; a failed save leaves it open.
      await modal.waitFor({ state: 'detached', timeout: TIMEOUT });

      // The PROFILE shows the new name: the hero renders `displayName()`.
      await page.reload({ waitUntil: 'networkidle' });
      await page.waitForTimeout(2000);

      const shown = (await page.locator('.UserCard-identity').first().innerText()).trim();

      if (!shown.includes(nickname)) {
        throw new Error(`the profile shows ${JSON.stringify(shown)}, not the nickname ${JSON.stringify(nickname)}`);
      }

      // Back to the shipped driver, so a later flow starts from the ordinary
      // forum.
      await api('/forum/api/settings', {
        method: 'POST',
        token: auth.token,
        body: { display_name_driver: 'username' },
      });
    },
  },

  {
    // The notification grid's checkboxes must be ENABLED, and a change must
    // persist.
    //
    // The grid renders one row per notification KIND and one column per
    // CHANNEL (the web alert and the email), and a cell is DISABLED unless the
    // reader's `preferences` map names the key `notify_{kind}_{channel}`.
    //
    // The server publishes a preference for every DECLARED kind, and the
    // vendored grid renders the core's `discussionRenamed` row unconditionally
    // (upstream's core grid hardcodes it, because upstream's core sends that
    // notification). So the two halves have to agree — and when they did not,
    // the row rendered as a pair of DEAD controls: the reader could not turn
    // the notification on, and the page looked broken.
    name: 'member: the notification grid is enabled and a change persists',
    as: 'member',
    async run({ page }) {
      await page.goto(`${baseUrl}/forum/settings`, { waitUntil: 'networkidle' });

      // The grid.
      const grid = page.locator('.NotificationGrid');
      await grid.waitFor({ timeout: TIMEOUT });

      // Every checkbox must be enabled. A disabled one is a control that
      // changes nothing, and it is silent — the page looks like a form.
      const disabled = await grid.locator('input[type=checkbox][disabled]').count();
      if (disabled > 0) {
        const kinds = await grid.locator('tbody tr').allInnerTexts();
        throw new Error(`the notification grid has ${disabled} disabled checkbox(es): ${JSON.stringify(kinds)}`);
      }

      // There is at least one checkbox, or the grid rendered nothing.
      const total = await grid.locator('input[type=checkbox]').count();
      if (total === 0) {
        throw new Error('the notification grid rendered no checkboxes');
      }

      // Turn one OFF and reload: the change must have persisted.
      const first = grid.locator('input[type=checkbox]').first();
      const wasChecked = await first.isChecked();

      await first.click();
      // The save is a PATCH to the user resource; the spinner clears when it
      // lands.
      await page.waitForTimeout(500);

      await page.reload({ waitUntil: 'networkidle' });
      const reloaded = page.locator('.NotificationGrid input[type=checkbox]').first();
      await reloaded.waitFor({ timeout: TIMEOUT });

      const nowChecked = await reloaded.isChecked();
      if (nowChecked === wasChecked) {
        throw new Error(`the notification preference did not persist (checked=${wasChecked}, after reload=${nowChecked})`);
      }

      // Put it back, so a rerun is clean.
      await reloaded.click();
      await page.waitForTimeout(500);
    },
  },
  {
    // A ROUTE IS NOT A DOOR.
    //
    // The leaderboard page existed at `/rankings` and NOTHING pointed at it, so
    // the only way to reach it was to type the URL. A page nobody can find is
    // a page nobody uses, and the operator who enabled gamification sees no
    // difference from an instance that never had it.
    //
    // The link is gated on `canViewRankingPage`, the same attribute the page
    // branches on — so the test also pins that the gate is OPEN for a member.
    name: 'member: the leaderboard is reachable from the index sidebar',
    as: 'member',
    async run({ page }) {
      await page.goto(`${baseUrl}/forum/`, { waitUntil: 'networkidle' });

      const link = page.locator('.IndexPage-nav a', { hasText: 'Rankings' });
      await link.first().waitFor({ timeout: TIMEOUT });

      const href = await link.first().getAttribute('href');
      if (!href || !href.includes('/rankings')) {
        throw new Error(`the Rankings link points nowhere useful: ${href}`);
      }

      // And it opens the page the link promises — not the SPA shell with a
      // 200, which is how an unrouted path presents itself.
      await link.first().click();
      await page.waitForURL((url) => url.pathname.includes('/rankings'), { timeout: TIMEOUT });

      await page.locator('.RankingsPage, .Leaderboard').first().waitFor({ timeout: TIMEOUT });
    },
  },
  {
    // A POLL IS CREATED FROM THE POST CONTROL, AND ONLY FROM THERE.
    //
    // Creating a poll is a chain, not a control: a route, the permission that
    // governs it, the flag that gates the button, the modal, and the model
    // registration. Any one of them missing leaves the others looking correct
    // — which is how it shipped (no route at all, so the only way to make a
    // poll was a superuser inserting rows in `/_/`), and then how a `Modal`-based
    // dialog would have looked: only `FormModal` wraps its content in a `<form>`
    // and routes the submit event, so a plain `Modal` renders a complete-looking
    // form whose button saves NOTHING, with no error anywhere.
    //
    // Nothing below can be checked from Go: the route answers without a click,
    // and the bundle parses without opening. This is the layer that sees it.
    name: 'member: a poll is created from the post control',
    as: 'member',
    async run({ page, auth }) {
      const created = await api('/forum/api/discussions', {
        method: 'POST',
        token: auth.token,
        body: {
          data: {
            type: 'discussions',
            attributes: { title: unique('Poll discussion'), content: 'Created by the forum smoke.' },
          },
        },
      });

      const slug = created?.data?.attributes?.slug;
      if (!slug) throw new Error(`the discussion was not created: ${JSON.stringify(created).slice(0, 300)}`);

      await page.goto(`${baseUrl}/forum/d/${slug}`, { waitUntil: 'networkidle' });

      // The control lives in the post's own "..." menu, which is the moderation
      // item list — the author sees it because `canStartPoll` asks the
      // OWNERSHIP question, not the moderator grant.
      const toggle = page.locator('.Post-controls .Dropdown-toggle').first();
      await toggle.waitFor({ timeout: TIMEOUT });
      await toggle.click();

      await page.waitForTimeout(500);
      // The item's button is a `Button` with an icon and a label, and the
      // component renders it with the `hasIcon` class rather than `Button` —
      // so the item is matched by its TEXT inside the open menu, not by a class
      // that the menu's own buttons do not carry.
      const addPoll = page.locator('.Post-controls .Dropdown-menu li button', { hasText: 'Add Poll' }).first();
      await addPoll.waitFor({ timeout: TIMEOUT }).catch(async () => {
        const state = await page.evaluate(() => ({
          open: document.querySelector('.Post-controls')?.classList.contains('open'),
          items: [...document.querySelectorAll('.Post-controls .Dropdown-menu li')].map((li) => li.className),
        }));
        throw new Error(`the Add Poll control is not in the post menu: ${JSON.stringify(state)}`);
      });
      await addPoll.click();

      const modal = page.locator('.CreatePollModal');
      await modal.waitFor({ timeout: TIMEOUT });

      const question = unique('Which smoke?');
      await modal.locator('input.FormControl').first().fill(question);
      await modal.locator('.CreatePollModal-answer input').nth(0).fill('First answer');
      await modal.locator('.CreatePollModal-answer input').nth(1).fill('Second answer');

      // The confirm control is enabled, and the FORM validates: the same two
      // limits the server enforces (a question, two distinct answers) produce
      // upstream's messages instead of a request the server refuses. A
      // `disabled` gate would be derived state - only as fresh as the last
      // redraw - which is how a completed form kept its button dead.
      await modal.locator('.Button--primary').first().click();

      // **THE SERVER IS THE PROOF.** Creating a poll is a chain — a route, the
      // permission that governs it, the flag that gates the button, the modal,
      // the model registration — and every link can fail while the others look
      // right: no route at all (the state this shipped in), a `Modal` that
      // renders a form and saves nothing, a click handler the form never
      // reaches. So the flow drives the UI and then asks the API what actually
      // landed.
      await page.waitForTimeout(1000);

      const postId = await page.evaluate(() => {
        const post = window.app.store.all('posts')[0];
        return post ? post.id() : null;
      });

      if (!postId) throw new Error('the discussion page has no post to read back');

      const saved = await api(`/forum/api/posts/${postId}`, { token: auth.token });
      const pollIdentifiers = saved?.data?.relationships?.polls?.data ?? [];

      if (pollIdentifiers.length !== 1) {
        const open = await page.evaluate(() => !!document.querySelector('.CreatePollModal'));
        throw new Error(
          `the poll was not created (the post carries ${pollIdentifiers.length} polls, and the dialog is ${open ? 'still open' : 'closed'})`
        );
      }

      const poll = (saved.included ?? []).find((item) => item.type === 'polls' && item.id === pollIdentifiers[0].id);

      if (!poll) throw new Error('the post names a poll that did not travel in `included`');
      if (poll.attributes.question !== question) {
        throw new Error(`the saved poll carries the question ${JSON.stringify(poll.attributes.question)}, not ${JSON.stringify(question)}`);
      }

      const options = (saved.included ?? []).filter((item) => item.type === 'poll_options' && item.relationships?.poll?.data?.id === poll.id);

      if (options.length !== 2) {
        throw new Error(`the saved poll carries ${options.length} options, not the 2 that were typed`);
      }
    },
  },
  {
    name: 'wiki: a renamed site reaches the served shell',
    async run({ auth }) {
      const before = await api('/wiki/api/branding');
      const siteName = unique('Smoke Wiki');

      const updated = await api('/wiki/api/branding', {
        method: 'PUT',
        token: auth.token,
        body: { siteName },
      });

      // A 200 WITH NO BODY is the failure that produced
      // "Cannot read properties of null (reading 'faviconFile')" in the SPA: its
      // transport resolves an ok response with no JSON to `null`.
      if (!updated || updated.siteName !== siteName) {
        throw new Error(`the branding write did not answer the configuration: ${JSON.stringify(updated)}`);
      }

      const shell = await (await fetch(`${baseUrl}/wiki/`)).text();
      if (!shell.includes(siteName)) {
        const title = /<title>([^<]*)/.exec(shell)?.[1] ?? '?';
        throw new Error(`the served shell does not carry the new site name (its title reads "${title}")`);
      }

      // Leave the instance as it was found, so a rerun is clean.
      await api('/wiki/api/branding', { method: 'PUT', token: auth.token, body: { siteName: before.siteName } });
    },
  },
];

/**
 * A browser context signed in as the administrator.
 *
 * The forum reads PocketBase's own token from a cookie (`forum_access_token`),
 * and `forum_csrf` is the value it echoes in `X-CSRF-Token`.
 */
async function signedInContext(browser, auth) {
  const hostname = new URL(baseUrl).hostname;
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } });

  await context.addCookies([
    { name: 'forum_access_token', value: auth.token, domain: hostname, path: '/' },
    { name: 'forum_csrf', value: `smoke-${RUN_ID}`, domain: hostname, path: '/' },
  ]);

  const page = await context.newPage();

  // A page error is always a defect: reading a field off `null` (the SPA's
  // transport for an `ok` response with no JSON) is how half of these bugs
  // presented, and it never reaches the network log. The list lives here rather
  // than on the Page object, which is a proxy that may not take properties.
  if (DEBUG) {
    page.on('console', (message) => process.stdout.write(`[smoke]   console.${message.type()}: ${message.text().slice(0, 300)}\n`));
    page.on('requestfailed', (request) => process.stdout.write(`[smoke]   request failed: ${request.method()} ${request.url()}\n`));
    page.on('response', async (response) => {
      if (response.status() >= 400) {
        process.stdout.write(
          `[smoke]   ${response.status()} ${response.request().method()} ${response.url()} — ${(await response.text().catch(() => '')).slice(0, 300)}\n`
        );
      }
    });
  }

  const errors = [];
  page.on('pageerror', (error) => {
    const message = error.message.split('\n')[0];
    process.stdout.write(`[smoke]   page error: ${message}\n`);
    errors.push(message);
  });

  return { context, page, errors };
}

async function main() {
  let instance = null;
  let browser = null;

  try {
    if (!process.env.RIFF_SMOKE_BASE_URL) {
      instance = await bootInstance();
      process.env.RIFF_SMOKE_BASE_URL = `http://127.0.0.1:${PORT}`;
    }

    baseUrl = process.env.RIFF_SMOKE_BASE_URL.replace(/\/+$/, '');

    const auth = await authenticate(instance);
    const member = await createMember();
    log(`signed in as ${auth.email} (administrator) and ${member.email} (member) on ${baseUrl}`);

    const { chromium } = loadPlaywright();
    browser = await chromium.launch({
      headless: HEADLESS,
      executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined,
    });

    for (const flow of flows) {
      if (ONLY && !flow.name.includes(ONLY)) continue;

      const identity = flow.as === 'member' ? member : auth;
      const { context, page, errors } = await signedInContext(browser, identity);

      try {
        await flow.run({ page, auth: identity, admin: auth });

        if (errors.length) throw new Error(`the page raised an uncaught error: ${errors[0]}`);

        results.push({ name: flow.name, ok: true });
        log(`PASS  ${flow.name}`);
      } catch (error) {
        results.push({ name: flow.name, ok: false, error: error.message });
        log(`FAIL  ${flow.name}\n        ${error.message.split('\n').join('\n        ')}`);
      } finally {
        await context.close();
      }
    }
  } finally {
    if (browser) await browser.close();
    if (instance) await instance.stop();
  }

  const failed = results.filter((result) => !result.ok);

  // A failing flow is usually the backend's answer, so show what the instance
  // itself said. In CI this is the only place that output exists.
  if (failed.length && instance?.output) {
    log('');
    log('the instance said:');
    for (const line of instance.output().split('\n').slice(-40)) log(`  ${line}`);
  }

  log('');
  log(`${results.length - failed.length}/${results.length} flows passed`);

  process.exit(failed.length === 0 ? 0 : 1);
}

main().catch((error) => {
  log(`the smoke could not run: ${error.message}`);
  process.exit(1);
});
