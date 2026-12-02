// The hero of a tag's page.
//
// Upstream's `js/src/forum/components/TagHero.js`: the tag's name, its
// description, and its colour as the hero background.
//
// The colour is returned from `style()` rather than written onto the vnode's
// attrs, because that is what THIS port's `Hero` reads (`Hero.view()` renders
// `style={this.style()}`). Upstream's `addTagFilter` sets `vnode.attrs.style`,
// which works against upstream's Hero and would be silently dropped here.
import Hero from 'flarum/forum/components/Hero';
import classList from 'flarum/common/utils/classList';
import textContrastClass from 'flarum/common/helpers/textContrastClass';
import ItemList from 'flarum/common/utils/ItemList';

import { tagIcon } from '../helpers';

export default class TagHero extends Hero {
  className() {
    const tag = this.attrs.model;
    const color = tag.color();

    return classList('TagHero', color ? classList('TagHero--colored', textContrastClass(color)) : '');
  }

  style() {
    const color = this.attrs.model.color();

    return color ? { '--hero-bg': color } : undefined;
  }

  /**
   * The hero's contents.
   *
   * It is an ItemList, because that is the contract: the core's `Hero`
   * calls `this.bodyItems().toArray()`, and an ARRAY has no `toArray`
   * method — so every tag page threw while rendering its hero, and the
   * page came up with no title, no description and no count.
   */
  bodyItems() {
    const tag = this.attrs.model;
    const items = new ItemList();

    items.add(
      'title',
      <h1 className="TagHero-title">
        {tagIcon(tag, { className: 'TagHero-icon' })}
        {tag.name()}
      </h1>,
      100
    );

    if (tag.description()) {
      items.add('description', <div className="TagHero-description">{tag.description()}</div>, 90);
    }

    // The count is upstream's: how many discussions the tag holds, which is
    // what makes a tag page feel populated before the list scrolls in.
    //
    // A PLAIN STRING rather than `app.translator.trans(...)`: this port
    // vendors no extension locale file, and core's catalogue has no
    // discussion-count key — a translation call would render the raw key.
    items.add(
      'meta',
      <div className="TagHero-meta">
        {tag.discussionCount()} {tag.discussionCount() === 1 ? 'discussion' : 'discussions'}
      </div>,
      80
    );

    return items;
  }
}
