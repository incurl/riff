// A tag in the index sidebar.
//
// It is upstream `flarum/tags`'s `js/src/forum/components/TagLinkButton.tsx`:
// a link to a tag's page that carries the tag's icon and its colour.
//
// **THE LINK IS THE TAG'S OWN PAGE, WITH THE SEARCH'S PARAMETERS KEPT.**
// The sidebar's other items (the "All Discussions" link, the "Rankings"
// link) carry `app.search.state.stickyParams()`, so a reader who filtered
// the list and then clicked a tag lands on that tag WITH the filter still
// applied. Upstream does the same, and it is why the tag link is not a
// bare `/t/<slug>`.
//
// **THE TAG'S OWN COLOUR IS THE LINK'S COLOUR**, through the `--color`
// custom property the tag's stylesheet reads.
import app from 'flarum/forum/app';
import Link from 'flarum/common/components/Link';
import LinkButton from 'flarum/common/components/LinkButton';
import classList from 'flarum/common/utils/classList';
import ItemList from 'flarum/common/utils/ItemList';

import { tagIcon } from '../helpers';

export default class TagLinkButton extends LinkButton {
  /**
   * The link's route.
   *
   * It is a STATIC method, because the core calls
   * `Component.initAttrs(attrs)` — the static one — when the component is
   * created. An instance method of the same name is never called, so the
   * route was never computed and every tag link rendered with an EMPTY
   * href: the names appeared in the sidebar and none of them went
   * anywhere.
   */
  static initAttrs(attrs) {
    super.initAttrs(attrs);

    const tag = attrs.model;

    attrs.params = attrs.params || {};
    attrs.params.tags = tag ? tag.slug() : 'untagged';

    // `app.route('tag', …)` is the ROUTE PATH, and the Link component
    // prepends the router's own prefix — so the path must NOT be
    // prefixed here, or the base path is doubled on a sub-path deploy.
    attrs.route = app.route('tag', attrs.params);
  }

  view(vnode) {
    const tag = this.attrs.model;
    const description = tag && tag.description();

    const className = classList('TagLinkButton hasIcon', { child: tag && tag.isChild() }, this.attrs.className);

    return (
      <Link
        className={className}
        href={this.attrs.route}
        style={tag && tag.color() ? { '--color': tag.color() } : undefined}
        title={description || undefined}
      >
        {this.linkItems(tag).toArray()}
      </Link>
    );
  }

  /**
   * The link's contents: the tag's icon and its name.
   *
   * It is an ItemList so that an extension can add to it without
   * overriding the whole view — upstream's shape.
   */
  linkItems(tag) {
    // It is an ItemList, not an array: the view calls `.toArray()` on it,
    // and an array has no such method — the whole sidebar render throws
    // and the tag list never appears.
    const items = new ItemList();

    items.add('icon', tagIcon(tag, { className: 'Button-icon' }), 100);
    items.add('label', <span className="Button-label">{tag ? tag.name() : 'Untagged'}</span>, 90);

    return items;
  }
}
