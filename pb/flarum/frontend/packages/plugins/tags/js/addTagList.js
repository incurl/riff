// The tag list in the index sidebar.
//
// It is upstream `flarum/tags`'s `js/src/forum/addTagList.js`, and it is
// the extension's FOURTH homepage surface — the one that turns the
// taxonomy into navigation rather than a page you have to know the URL
// of.
//
// Upstream's sidebar carries, from top to bottom:
//
//   - a "Tags" link to the taxonomy page;
//   - a separator;
//   - the POSITIONED tags (the primary ones), sorted;
//   - up to three UNPLACED tags, by discussion count, with a "More..." link.
//
// **THE LIST IS THE SHARED ONE.** It reads `app.tagList` — the state this
// port now shares — so the sidebar, the labels on a discussion and the
// `/tags` page all read the same list and pay for one request.
//
// **THE CHILDREN ARE SHOWN ONLY IN THE CONTEXT THAT HAS THEM.** A child
// tag belongs under its parent, so on the ordinary index only the roots
// are listed; on a tag's own page the children of that tag (and of its
// parent) are listed too, because that is where they are reachable.
//
// **THE "TAGS" PAGE SUPPRESSES THE LIST.** Upstream sets
// `app.current.set('noTagsList', true)` on the taxonomy page, because the
// page IS the list — showing it in the sidebar as well would say the same
// thing twice.
import app from 'flarum/forum/app';
import { extend } from 'flarum/common/extend';
import IndexSidebar from 'flarum/forum/components/IndexSidebar';
import Separator from 'flarum/common/components/Separator';
import LinkButton from 'flarum/common/components/LinkButton';

import TagLinkButton from './components/TagLinkButton';
import { currentTag, sortTags } from './helpers';

export default function addTagList() {
  extend(IndexSidebar.prototype, 'navItems', function (items) {
    // The link to the taxonomy page. It is the FIRST thing in the list,
    // because it is the entry point to every other tag.
    items.add(
      'tags',
      <LinkButton icon="fas fa-th-large" href={app.route('tags')}>
        Tags
      </LinkButton>,
      -10
    );

    // The taxonomy page lists the tags itself.
    if (app.current.get('noTagsList')) return;

    items.add('separator', <Separator />, -12);

    // The search's parameters, so a reader who filtered the list and
    // then clicked a tag keeps the filter.
    const params = app.search.state.stickyParams();
    const tags = app.store.all('tags');
    const current = currentTag();

    const addTag = (tag) => {
      let active = current === tag;

      // A child is active when its parent is the current tag: the
      // parent's page shows the child among its own.
      if (!active && current) {
        active = current.parent() === tag;
      }

      items.add(
        'tag' + tag.id(),
        <TagLinkButton model={tag} params={params} active={active}>
          {tag.name()}
        </TagLinkButton>,
        -14
      );
    };

    // The POSITIONED tags — the primary ones — sorted.
    sortTags(tags)
      .filter(
        (tag) =>
          tag.position() !== null &&
          (!tag.isChild() || (current && (tag.parent() === current || tag.parent() === current.parent())))
      )
      .forEach(addTag);

    // The UNPLACED tags — the secondary ones — by discussion count. They
    // are a "CLOUD": there is no hierarchy to show them in, so the most
    // discussed ones are what is worth the space.
    const more = tags.filter((tag) => tag.position() === null).sort((a, b) => b.discussionCount() - a.discussionCount());

    more.splice(0, 3).forEach(addTag);

    // And the link to the rest.
    if (more.length) {
      // **THE LABEL IS UPSTREAM'S, CHARACTER FOR CHARACTER.** Upstream's
      // catalogue says `more_link: More...` — THREE ASCII DOTS, not the
      // single ellipsis character `…`. The live forum renders "More...",
      // and a Unicode ellipsis is a different string to a reader (and to
      // a test that compares the label).
      items.add('moreTags', <LinkButton href={app.route('tags')}>More...</LinkButton>, -16);
    }
  });
}
