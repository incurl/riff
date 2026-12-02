// The Tags extension's helpers.
//
// They mirror upstream `flarum/tags`'s `js/src/common/helpers/` and
// `js/src/common/utils/sortTags.tsx`, so the admin page sorts and
// renders tags the way upstream's does.
//
// THE APP IS THE COMMON PROXY, not `flarum/forum/app`. These helpers are
// shared by the forum bundle AND the admin bundle (the admin tag tree and the
// permission scope both sort and label tags), and the admin app's core bundle
// carries no forum modules: importing `flarum/forum/app` there resolved to
// `undefined` ("No module found for core:forum/app") and every helper that
// touched it — `loadTags()` first — threw. `flarum/common/app` is the proxy
// over `window.app`, so it is whichever application is running, which is what
// upstream uses for code in `js/src/common/`.
import app from 'flarum/common/app';
import classList from 'flarum/common/utils/classList';
import Icon from 'flarum/common/components/Icon';
import Link from 'flarum/common/components/Link';
import textContrastClass from 'flarum/common/helpers/textContrastClass';

/**
 * What a tag the store does not have is called.
 *
 * It is upstream's `flarum-tags.lib.deleted_tag_text` ("Deleted" in `en.yml`),
 * kept as a plain string: this port vendors no upstream extension locale file,
 * so a `trans()` call would render the raw key.
 */
const DELETED_TAG_TEXT = 'Deleted';

/**
 * A tag's icon.
 *
 * It is upstream's `tagIcon`: the tag's own Font Awesome classes, in
 * the tag's colour when there is one.
 */
export function tagIcon(tag, attrs = {}, settings = {}) {
  const hasIcon = tag && tag.icon();
  const { useColor = true } = settings;

  attrs.className = classList([attrs.className, 'text-colored', !hasIcon && 'icon TagIcon']);

  if (tag && useColor) {
    attrs.style = attrs.style || {};
    attrs.style['--color'] = tag.color();
  } else if (!tag) {
    attrs.className += ' untagged';
  }

  // Rendered through the Icon component so the global icon behaviour
  // (a forced FontAwesome style, say) applies to tag icons too.
  return hasIcon ? <Icon name={tag.icon()} {...attrs} /> : <span {...attrs} />;
}

/**
 * Sort tags the way upstream's `sortTags` does.
 *
 * The order is not a plain position sort: a SECONDARY tag has no
 * position at all, so the rule is by kind first, and then by position
 * within the kind. Two tags of the same kind under the SAME parent
 * compare their own positions, because a child's position is local to
 * its parent; two CHILDREN compare their PARENTS' positions, because
 * that is where the child sits in the overall order.
 *
 * A secondary tag sorts by its discussion count, descending.
 */
export function sortTags(tags) {
  // `hasMany` maps a relationship's identifiers through the store WITHOUT
  // dropping the ones that have not arrived, so `discussion.tags()` can hold
  // `undefined` entries. Sorting one would throw on `position()`, and the
  // whole discussion list would fail to render — a much worse outcome than a
  // missing badge.
  return (tags || []).filter(Boolean).slice(0).sort((a, b) => {
    const aPos = a.position();
    const bPos = b.position();

    // Both secondary: by discussion count, descending.
    if (aPos === null && bPos === null) return b.discussionCount() - a.discussionCount();

    // Just one secondary: the primary tag comes first.
    if (bPos === null) return -1;
    if (aPos === null) return 1;

    // Both primary from here on.
    const aParent = a.parent();
    const bParent = b.parent();

    // The same parent: the positions are local, so compare them
    // directly.
    if (aParent === bParent) return aPos - bPos;

    // Both children: compare the parents' positions.
    if (aParent && bParent) return aParent.position() - bParent.position();

    // A child against its own parent: the parent comes first.
    if (aParent) return aParent === b ? 1 : aParent.position() - bPos;
    if (bParent) return bParent === a ? -1 : aPos - bParent.position();

    return 0;
  });
}

/**
 * A tag's page URL.
 *
 * It is `app.route('tag', …)` — upstream's builder — and it returns the
 * PREFIXED url (`/forum/t/support` on a `/forum` mount, `/t/support` at the
 * root), because `Application.route` prepends `forum.basePath` whenever the
 * router's prefix is empty, which this port sets it to.
 *
 * **THE UNPREFIXED FORM IS BROKEN ON A SUB-PATH MOUNT.** `/t/<slug>` was
 * returned here, and every caller used it as a URL: the `/tags` tiles put it
 * in an `<a href>` and in `m.route.set`, and the hero's tag labels put it in
 * a `Link`. On `/forum` the browser asked for `/t/<slug>` (the SPA catch-all),
 * and `m.route.set('/t/<slug>')` matched no route because `mapRoutes`
 * registers `basePath + path` — so clicking a tag tile landed on the index.
 *
 * @param {object} tag
 * @returns {string}
 */
export function tagPath(tag) {
  return app.route('tag', { tags: tag.slug() });
}

/**
 * One tag, as a label.
 *
 * It is upstream `flarum/tags`'s `common/helpers/tagLabel`, MARKUP FOR MARKUP:
 *
 *   <span class="TagLabel colored text-contrast--dark" style="--tag-bg: #4B93D1">
 *     <span class="TagLabel-text">
 *       <i class="icon fa-regular fa-life-ring TagLabel-icon text-colored"></i>
 *       <span class="TagLabel-name">Support</span>
 *     </span>
 *   </span>
 *
 * **THE TAG'S COLOUR IS THE LABEL'S BACKGROUND.** The port used to draw its
 * own colour DOT beside the text, which is not upstream's look: a coloured tag
 * is a filled pill, and `text-contrast--dark`/`--light` sets `--contrast-color`
 * so the name flips to whatever reads on that fill.
 *
 * @param {object} tag
 * @param {{link?: boolean, className?: string}} options
 * @returns {object}
 */
export function tagLabel(tag, { link = false, className } = {}) {
  // Upstream builds the class as a STRING, not through `classList`, so an
  // uncoloured label keeps its trailing space (`class="TagLabel "`) — the
  // attribute is part of the markup upstream renders.
  const attrs = { style: {} };

  attrs.className = 'TagLabel ' + (className || '');

  if (tag) {
    const color = tag.color();

    if (color) {
      attrs.style['--tag-bg'] = color;
      attrs.className = classList(attrs.className, 'colored', textContrastClass(color));
    }

    // The description is the tooltip, and only a LINKED label carries it:
    // upstream sets `title` and `href` together.
    if (link) {
      attrs.title = tag.description() || '';
      attrs.href = tagPath(tag);
    }

    if (tag.isChild()) {
      attrs.className += ' TagLabel--child';
    }
  } else {
    // A tag the store does not have renders as upstream's "Deleted".
    attrs.className += ' untagged';
  }

  return m(
    link ? Link : 'span',
    attrs,
    <span className="TagLabel-text">
      {tag && tag.icon() ? tagIcon(tag, { className: 'TagLabel-icon' }, { useColor: false }) : null}
      <span className="TagLabel-name">{tag ? tag.name() : DELETED_TAG_TEXT}</span>
    </span>
  );
}

/**
 * A list of tags, as one label group.
 *
 * Upstream renders the tags SORTED, so the primary tag leads — the order is
 * what makes the first tag's colour the hero's colour.
 *
 * @param {object[]} tags
 * @param {{link?: boolean, className?: string}} options
 * @returns {object}
 */
export function tagsLabel(tags, { link = false, className } = {}) {
  const children = [];

  if (tags) {
    sortTags(tags).forEach((tag) => {
      // Upstream keeps an UNRESOLVED identifier when it is the only tag, so
      // a discussion whose tag the store never received still renders a
      // "Deleted" badge rather than an empty gap. `sortTags` drops falsy
      // entries here (a `hasMany` does not filter), so in practice this
      // keeps the shape without ever passing `undefined` to `tagLabel`.
      if (tag || tags.length === 1) {
        children.push(tagLabel(tag, { link }));
      }
    });
  } else {
    children.push(tagLabel());
  }

  return <span className={classList('TagsLabel', className)}>{children}</span>;
}

/**
 * Load the tag list into the store.
 *
 * It is upstream's `app.tagList.load()`, and the state is the ONE place
 * the list lives: the tags page, the labels on a discussion, the sidebar
 * and the filter all read it, so a list of 20 discussions issues ONE
 * request and not twenty.
 *
 * A failure is not fatal: the discussions still render, just without tags.
 * The state's own promise is cleared on failure, so a later redraw
 * retries.
 *
 * It lives here rather than in `forum.js` because the labels, the tag page
 * and the filter all need it, and a second copy would be a second request.
 *
 * @returns {Promise<object[]>}
 */
export function loadTags(includes = []) {
  return app.tagList.load(includes);
}

/** The cached tag for the current route. */
let activeTag = null;

/** Whether a tag-list request is in flight. */
let loadingTags = false;

/**
 * Find a loaded tag by slug, case-insensitively.
 *
 * @param {string} slug
 * @returns {object | null}
 */
export function findBySlug(slug) {
  return (
    app.store.all('tags').find((tag) => (tag.slug() || '').localeCompare(slug, undefined, { sensitivity: 'base' }) === 0) || null
  );
}

/**
 * The sort a tag page opens in.
 *
 * Upstream's `tagDefaultSort`: the tag's stored `defaultSort`, and only when
 * the sort map knows it. The stored value is a **URL key** (`latest`), not an
 * API sort (`-lastPostedAt`) — the admin's dropdown writes the map's keys, and
 * an unknown value sent to the server would be an ordering it cannot apply,
 * so it is ignored and the forum's own default wins.
 *
 * It reads the STORE, so on a cold load it returns `null` until `loadTags()`
 * has filled it. That is why the tag page's first request waits for the tag
 * list (`forum.js::addTagFilter`): a sort discovered after the list has
 * arrived is a sort nothing re-requests.
 *
 * @param {string} slug
 * @returns {string | null}
 */
export function tagDefaultSort(slug) {
  if (!slug) {
    return null;
  }

  const tag = findBySlug(slug);
  const defaultSort = tag ? tag.defaultSort() : null;

  return defaultSort && defaultSort in app.discussions.sortMap() ? defaultSort : null;
}

/**
 * The tag the current route points at, if any.
 *
 * Upstream hangs this off the application (`app.currentTag()`); this keeps it
 * module-local, because nothing else needs it and a module-local cache cannot
 * leak a stale tag into a route that has none.
 *
 * The lookup is by SLUG against the store, which `loadTags()` fills. It
 * deliberately does not call `GET /api/tags/{slug}`: the port's show route
 * takes an ID, so a slug lookup would 404.
 *
 * @returns {object | null}
 */
export function currentTag() {
  const slug = m.route.param('tags');

  if (!slug) {
    activeTag = null;

    return null;
  }

  if (activeTag && (activeTag.slug() || '').localeCompare(slug, undefined, { sensitivity: 'base' }) === 0) {
    return activeTag;
  }

  const found = findBySlug(slug);

  if (found) {
    activeTag = found;

    return found;
  }

  // Not in the store yet: on a cold load of `/t/<slug>` the boot payload
  // carries the discussions but not necessarily this tag. Load the list once,
  // then redraw so the hero and the title appear.
  if (!loadingTags) {
    loadingTags = true;

    loadTags()
      .then(() => {
        activeTag = findBySlug(slug);
        m.redraw();
      })
      .catch(() => {})
      .finally(() => {
        loadingTags = false;
      });
  }

  return null;
}
