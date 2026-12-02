// The Tags extension's forum initialiser.
//
// This mirrors upstream `flarum/tags`'s forum half, which registers SIX
// behaviours (`js/src/forum/index.ts`) plus a route model:
//
//   addTagList()     the shared tag list
//   addTagFilter()   the tag page's hero, title, button colour, the
//                    `filter[tag]` the discussion list sends, and the sort
//                    the page opens in
//   addTagLabels()   labels on list items, and on a discussion's hero
//   addTagControl()  the "Edit tags" control on a discussion (addTagControl.js)
//   addTagComposer() the composer's tag picker (addTagComposer.js)
//   addTagSearchSource()  the Tags section of the header's search dropdown
//   extendRealtime() (NOT ported: this port has no realtime extension)
//
// plus `Extend.Routes()` for `/tags` and `/t/:tags`, `Extend.Model(Discussion)`
// for the `tags` relation and `canTag`, and `Extend.Search()` for the `tag:`
// gambit.
//
// A Flarum extension bundle exports `{ extend: [...] }`. The boot shell loads
// the bundle, hands `flarum.extensions` to `app.bootExtensions`, and each
// entry's `extend(app, { name, exports })` runs before mount.
//
// NOTHING may touch `app.forum`, `app.session` or `app.store` at module scope:
// the shell runs `app.load(payload)`, then `app.bootExtensions(...)`, and only
// then `app.boot()` — and `app.boot()` is what assigns `app.forum` and
// `app.session`. `app.request` reads `this.session.csrfToken`, so a request
// fired from an extender throws on an undefined session.
//
// The work is therefore deferred to `app.beforeMount`, which runs inside
// `app.boot()` after the forum and the session exist.
import app from 'flarum/forum/app';
import Extend from 'flarum/common/extenders';
import { extend as extendMethod, override } from 'flarum/common/extend';
import classList from 'flarum/common/utils/classList';
import textContrastClass from 'flarum/common/helpers/textContrastClass';
import Discussion from 'flarum/common/models/Discussion';
import DiscussionHero from 'flarum/forum/components/DiscussionHero';
import DiscussionListItem from 'flarum/forum/components/DiscussionListItem';
import GlobalSearch from 'flarum/forum/components/GlobalSearch';
import IndexPage from 'flarum/forum/components/IndexPage';
import IndexSidebar from 'flarum/forum/components/IndexSidebar';
import DiscussionListState from 'flarum/forum/states/DiscussionListState';
import GlobalSearchState from 'flarum/forum/states/GlobalSearchState';

import { Tag } from './models';
import { currentTag, loadTags, sortTags, tagDefaultSort, tagsLabel } from './helpers';
import { addTagComposer } from './addTagComposer';
import DiscussionTaggedPost from './components/DiscussionTaggedPost';
import GlobalTagsSearchSource from './components/GlobalTagsSearchSource';
import TagGambit from './query/TagGambit';
import addTagControl from './addTagControl';
import TagHero from './components/TagHero';
import TagsIndexPage from './components/TagsIndexPage';
import TagListState from './states/TagListState';
import addTagList from './addTagList';

export const extend = [
  // The store needs to know the `tags` type, or it refuses the payload:
  // `pushObject` throws "Pushing object of type `tags` not allowed" for a type
  // that is not registered as a model.
  new Extend.Store().add('tags', Tag),

  // `/tags` lists the taxonomy; `/t/:slug` is the ordinary index page filtered
  // to one tag — upstream's arrangement. The helper makes the pretty URL the
  // one every link uses.
  new Extend.Routes()
    .add('tags', '/tags', TagsIndexPage)
    .add('tag', '/t/:tags', IndexPage)
    .helper('tag', (tag) => app.route('tag', { tags: tag.slug() })),

  // A discussion carries its tags and the caller's tagging permission. Both
  // are already on the wire; declaring them here is what turns them into
  // `discussion.tags()` and `discussion.canTag()`.
  new Extend.Model(Discussion).hasMany('tags').attribute('canTag'),

  // `tag:slug` / `-tag:slug` in the search box. The gambit writes the same
  // `filter[tag]` the tag page's route param writes, so the server has ONE
  // implementation of "filter by tag".
  new Extend.Search().gambit('discussions', TagGambit),

  // The post that records that a discussion was retagged. Without a
  // component for the type, the post renders as an ordinary comment —
  // which is how a tag change would appear in the stream.
  new Extend.PostTypes().add('discussionTagged', DiscussionTaggedPost),

  {
    extend() {
      // **THE TAG LIST IS THE APPLICATION'S**, upstream's
      // `app.tagList = new TagListState()`. It is one instance for the
      // whole application, so the tags page, the labels on a discussion,
      // the sidebar and the filter all read ONE list and pay for ONE
      // request.
      //
      // It is set HERE rather than in an `app.initializers.add(...)`,
      // because the extender runs during `app.bootExtensions(...)` — which
      // is before the initializers — and the state has to exist before
      // anything asks for it. The admin bundle sets its own, because the
      // admin application is a different application with its own `window.app`.
      app.tagList = new TagListState();

      addTagList();
      addTagLabels();
      addTagFilter();
      addTagComposer();
      addTagControl();
      addTagSearchSource();

      // One shared tag-list request for the whole page load: the labels, the
      // sidebar and `/tags` all read from it.
      //
      // Guarded because `beforeMount` only exists once the application has
      // booted: the extension's own bundle is also evaluated by harnesses (the
      // Jest bundle test drives every extender against a stub app), and an
      // unguarded call would make the whole bundle throw instead of
      // registering.
      if (typeof app.beforeMount === 'function') {
        app.beforeMount(() => {
          loadTags()
            .then(() => m.redraw())
            .catch(() => {});
        });
      }
    },
  },
];

/**
 * The Tags section of the header's search dropdown.
 *
 * Upstream's `TagSearcher` makes `GET /api/tags?filter[q]=` work, and its
 * core dropdown lists discussions, posts and users — so the searcher has no
 * client-side consumer upstream. Here it gets one, because a tag with no
 * discussions yet is otherwise findable by nothing at all.
 *
 * The section is gated on `canViewForum`, like the discussion and post
 * sections of the core dropdown: a tag page is a discussion listing, so a
 * caller who may not read discussions has nothing to do with a tag result.
 */
function addTagSearchSource() {
  extendMethod(GlobalSearch.prototype, 'sourceItems', function (items) {
    if (!app.forum.attribute('canViewForum')) return;

    items.add('tags', new GlobalTagsSearchSource());
  });
}

/**
 * Labels on a discussion, in both places upstream puts them.
 *
 * Upstream's `addTagLabels` extends THREE things, and the label on a list item
 * is only the first. The other two are what make a discussion page wear its
 * tag: the tag stack above the title, and the hero's background colour taken
 * from the first tag.
 */
function addTagLabels() {
  // The discussion list.
  extendMethod(DiscussionListItem.prototype, 'infoItems', function (items) {
    const tags = this.attrs.discussion.tags();

    if (tags && tags.length) {
      items.add('tags', tagsLabel(tags), 10);
    }
  });

  // The discussion's own hero: the tags go ABOVE the title, and each one
  // links to its tag page.
  extendMethod(DiscussionHero.prototype, 'items', function (items) {
    const tags = this.attrs.discussion.tags();

    if (tags && tags.length) {
      items.add('tags', tagsLabel(tags, { link: true }), 5);
    }
  });

  // The hero's colour comes from the FIRST tag, sorted — the primary one.
  //
  // Upstream writes this onto the vnode's attrs (`view.attrs.style`). That
  // does not work here: this port's `Hero.view()` renders `style={this.style()}`
  // and `classList('Hero', this.className())`, so attrs are never consulted.
  // The same information is returned from the two methods the port does read.
  override(DiscussionHero.prototype, 'style', function (original) {
    const tags = sortTags(this.attrs.discussion.tags() || []);

    if (tags.length && tags[0].color()) {
      return { '--hero-bg': tags[0].color() };
    }

    return original();
  });

  override(DiscussionHero.prototype, 'className', function (original) {
    const tags = sortTags(this.attrs.discussion.tags() || []);
    const color = tags.length ? tags[0].color() : null;

    if (!color) return original();

    return classList(original(), 'DiscussionHero--colored', textContrastClass(color));
  });
}

/**
 * The tag a page is filtered to.
 *
 * Four things have to agree for a tag page to work, and upstream wires all
 * four:
 *
 *   1. the route param reaches the search state, so the list request carries
 *      it — together with the tag's `defaultSort`, which is the order the
 *      page opens in;
 *   2. the request sends `filter[tag]`, which this port's `GET /api/discussions`
 *      already understands (`DiscussionFilter.TagID`);
 *   3. the page says WHICH tag it is — hero, title, and the colour of the
 *      "start a discussion" button;
 *   4. the sort control says which sort the page is in.
 */
function addTagFilter() {
  // 1. The route param becomes a search param, and so does the tag's default
  //    sort.
  //
  //    Never when the address already carries a sort: a reader's choice
  //    outranks the tag's default.
  extendMethod(GlobalSearchState.prototype, 'params', function (params) {
    params.tags = m.route.param('tags');

    if (!params.sort) {
      const defaultSort = tagDefaultSort(params.tags);

      if (defaultSort) params.sort = defaultSort;
    }
  });

  // 1b. The sort control's label, and what `changeSort` treats as the default
  //     (so choosing the tag's own default keeps it out of the address).
  override(GlobalSearchState.prototype, 'defaultSort', function (original) {
    return tagDefaultSort(m.route.param('tags')) || original();
  });

  // 1c. A COLD load of `/t/<slug>` waits for the tag list before it asks for
  //     discussions.
  //
  //     Without the wait the first request goes out with no sort — the tag is
  //     not in the store yet — the list arrives in the forum's default order,
  //     and nothing re-requests it when the tags do arrive, so the page shows
  //     the tag's sort in the control and the forum's order in the list. The
  //     tag list is one small request, and this only runs for the first page
  //     of a tag route whose tag is still unknown.
  override(DiscussionListState.prototype, 'loadPage', function (original, page = 1) {
    const slug = m.route.param('tags');

    if (page !== 1 || !slug || currentTag()) {
      return original(page);
    }

    // `currentTag()` is what starts the request; this waits for the same
    // shared promise. A failure is not fatal — the list loads unsorted, the
    // same behaviour as before.
    return loadTags().then(
      () => original(page),
      () => original(page)
    );
  });

  // 2. The search param becomes a filter.
  //
  //    The sort is resolved HERE as well as in `params()`, because this is the
  //    moment the request is built: on a cold load the tag list may have
  //    arrived since the page mounted, and `params()` is only consulted when
  //    the page is created.
  //
  //    Upstream ALSO pushes `tags,parent` into `include` here. This port
  //    cannot: a tag resource is serialised by the tags PLUGIN, and the
  //    core's `included` array only builds the resources IT knows — users,
  //    posts, groups. The store is filled instead by `loadTags()` (the
  //    plugin's own `GET /api/tags`), which loads EVERY tag once per page
  //    load, so `discussion.tags()` resolves the same way. Asking for an
  //    include the server cannot answer would be a request whose answer
  //    silently lacks what was asked for.
  extendMethod(DiscussionListState.prototype, 'requestParams', function (params) {
    const tags = this.params ? this.params.tags : null;

    if (tags) {
      params.filter = params.filter || {};
      params.filter.tag = tags;

      if (!this.params.sort) {
        const defaultSort = tagDefaultSort(tags);

        // The map holds the API sort (`-lastPostedAt`), which is what the
        // request needs; `tagDefaultSort` returns the URL key.
        if (defaultSort) params.sort = app.discussions.sortMap()[defaultSort];
      }
    }
  });

  // 3a. A tag page wears the tag's hero instead of the welcome hero.
  override(IndexPage.prototype, 'hero', function (original) {
    const tag = currentTag();

    return tag ? <TagHero model={tag} /> : original();
  });

  // 3b. The document title is the tag's name.
  extendMethod(IndexPage.prototype, 'setTitle', function () {
    const tag = currentTag();

    if (tag) app.setTitle(tag.name());
  });

  // 3c. The index's title control names the tag when none of its nav items is
  //     active — the case for a secondary tag outside the first few.
  extendMethod(IndexPage.prototype, 'view', function () {
    const tag = currentTag();

    if (tag) app.current.set('titleControlLabel', tag.name());
  });

  // 3d. The "start a discussion" button takes the tag's colour, and is
  //     disabled when the caller may not start a discussion there.
  extendMethod(IndexSidebar.prototype, 'items', function (items) {
    const tag = currentTag();

    if (!tag) return;

    const color = tag.color();
    const canStart = tag.canStartDiscussion() || !app.session.user;
    const button = items.get('newDiscussion');

    if (!button) return;

    if (color) {
      button.attrs.className = classList([button.attrs.className, 'Button--tagColored', textContrastClass(color)]);
      button.attrs.style = { '--color': color };
    }

    button.attrs.disabled = !canStart;
    button.children = canStart ? 'Start a Discussion' : 'You cannot start a discussion here';
  });
}
