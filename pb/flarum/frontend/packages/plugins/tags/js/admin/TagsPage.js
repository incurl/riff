// The Tags extension's admin page.
//
// It mirrors upstream `flarum/tags`'s `js/src/admin/components/TagsPage.js`:
// the tag TREE (primary and secondary, with create buttons and drag-to-
// reorder) on one tab, and the COUNT SETTINGS on another.
//
// The page is registered with `Extend.Admin().page(TagsPage)`, and the
// admin application renders a custom page INSTEAD of the plain
// settings list — so this file is where the tree lives.
//
// The settings half is upstream's too: four number fields, the two
// pairs being a minimum and a maximum.
import app from 'flarum/admin/app';
import ExtensionPage from 'flarum/admin/components/ExtensionPage';
import Button from 'flarum/common/components/Button';
import LoadingIndicator from 'flarum/common/components/LoadingIndicator';
import Form from 'flarum/common/components/Form';
import FormSection from 'flarum/admin/components/FormSection';
import FormSectionGroup from 'flarum/admin/components/FormSectionGroup';
import ItemList from 'flarum/common/utils/ItemList';
import EditTagModal from './EditTagModal';
import { sortTags, tagIcon } from '../helpers';

/**
 * One tag in the tree.
 *
 * The children are found by FILTERING THE STORE on `parent()`, which is what
 * upstream does — not from a `children` relationship, because the API does
 * not carry one: a tag serves its own `parent` relationship and nothing
 * points back. A `children()` accessor therefore read a relationship that is
 * never sent, returned nothing, and a nested tag vanished from the page
 * entirely (it is filtered out of the root list by `!tag.parent()` above).
 */
function tagItem(tag) {
  const isPrimary = !tag.isChild() && tag.position() !== null;

  return (
    <li data-id={tag.id()} style={{ color: tag.color() }}>
      <div className="TagListItem-info">
        {tagIcon(tag)}
        <span className="TagListItem-name">{tag.name()}</span>
        {/*
          A SECONDARY TAG IS CREATED FROM ITS PRIMARY TAG.

          The page's own "Create secondary tag" button makes an UNPLACED tag,
          which is upstream's flow and leaves it to a drag to say which
          primary tag it belongs to. This button is the one an administrator
          looks for: it opens the same modal with the parent preselected, so
          "add a secondary tag to this primary tag" is one click.
        */}
        {isPrimary && (
          <Button
            className="Button Button--link TagListItem-addChild"
            icon="fas fa-plus"
            aria-label={'Create a secondary tag under ' + tag.name()}
            title="Create a secondary tag under this tag"
            onclick={() => app.modal.show(EditTagModal, { primary: false, parentId: tag.id() })}
          />
        )}
        <Button
          className="Button Button--link"
          icon="fas fa-pencil-alt"
          aria-label={'Edit tag ' + tag.name()}
          onclick={() => app.modal.show(EditTagModal, { model: tag })}
        />
      </div>
      {isPrimary && (
        <ol className="TagListItem-children TagList">
          {sortTags(app.store.all('tags')).filter((child) => child.parent() === tag).map(tagItem)}
        </ol>
      )}
    </li>
  );
}

export default class TagsPage extends ExtensionPage {
  /**
   * The tag tree is loaded on demand: the admin payload does not carry
   * the tags, and the page is only opened by an administrator who
   * asked for it.
   */
  loading = true;

  /**
   * A regular redraw will not work for the tree, because sortable
   * reorders the DOM and that confuses Mithril's diffing. The key is
   * forced instead, so the list is re-rendered from scratch.
   */
  forcedRefreshKey = 0;

  oninit(vnode) {
    super.oninit(vnode);

    // The sortable library is ~120KB, so it is loaded only when this page is
    // opened.
    //
    // THE CALL IS `flarum.reg.asyncModuleImport`, NOT `import('flarum/…')`.
    // The shared Flarum webpack config rewrites `import('flarum/…')` into
    // exactly this call (`autoChunkNameLoader`), but its loader only covers
    // `src/` — an extension's sources live in `js/`, so the rewrite never
    // ran and the bare `import()` compiled to the config's SYNCHRONOUS
    // external, `flarum.reg.get('core', 'admin/utils/loadSortable')`. That is
    // `undefined` for a module the core registers with `addChunkModule` and
    // has not fetched: the chunk was never requested, `this.sortable` was
    // undefined, `onListOnCreate` returned early, and the page had NO DRAG AT
    // ALL — with a clean console and a rendered, read-only tree. The
    // registry's async loader loads the chunk and hands back the module with
    // its default filled in, which is what the `import()` spelling is meant
    // to do.
    Promise.all([this.loadTags(), flarum.reg.asyncModuleImport('flarum/admin/utils/loadSortable')])
      .then(([, sortableModule]) => {
        this.sortable = sortableModule.default;

        // A chunk that loads but carries no library is a broken build. Say
        // so once rather than rendering a page whose drag silently does
        // nothing — that is how this bug survived its first review.
        if (typeof this.sortable?.create !== 'function') {
          console.error('tags: the sortable library did not load, so drag-to-reorder is unavailable');
        }

        this.loading = false;

        m.redraw();
      })
      .catch((error) => {
        // The list must still render: read-only tags beat a spinner that
        // never clears, and the failure is logged rather than swallowed so
        // it can be diagnosed.
        console.error('tags: the tags page could not finish loading', error);

        this.loading = false;

        m.redraw();
      });
  }

  /**
   * Load the tag list into the store.
   *
   * It is `app.tagList.load()` — upstream's shared state — so the admin
   * page and the forum read ONE list. The page used to issue its own
   * request, and a second copy of the same read is a second request for
   * the same rows.
   *
   * The `parent` include is what the tree draws: a tag's own `parent`
   * relationship is the only thing that points back, so the tree filters
   * the STORE on it.
   */
  loadTags() {
    return app.tagList.load(['parent']);
  }

  /**
   * The page's tabs: the tag tree first, then the settings, then the
   * core's permissions tab.
   */
  pageTabItems() {
    const items = super.pageTabItems();
    const unsaved = this.isChanged() > 0;

    items.add('tags', { id: 'tags', label: 'Tags', icon: 'fas fa-tags' }, 100);
    items.add(
      'settings',
      {
        id: 'settings',
        label: 'Settings',
        icon: 'fas fa-sliders-h',
        indicator: unsaved,
        indicatorLabel: unsaved ? 'Unsaved changes' : undefined,
      },
      50
    );

    return items;
  }

  pageTabContent(tab, vnode) {
    if (tab === 'tags') return this.content(vnode);
    if (tab === 'settings') return this.settingsContent();

    return super.pageTabContent(tab, vnode);
  }

  /**
   * The tag tree: the primary tags and the secondary tags, each with a
   * create button.
   */
  content() {
    if (this.loading) {
      return <LoadingIndicator />;
    }

    const tags = sortTags(app.store.all('tags').filter((tag) => !tag.parent()));

    return (
      <div className="TagsContent">
        <div className="TagsContent-list" key={this.forcedRefreshKey} oncreate={this.onListOnCreate.bind(this)}>
          <FormSectionGroup>
            <FormSection className="TagGroup" label="Primary tags">
              <ol className="TagList TagList--primary">
                {tags
                  .filter((tag) => tag.position() !== null && !tag.isChild())
                  .map(tagItem)}
              </ol>
              <Button className="Button TagList-button" icon="fas fa-plus" onclick={() => app.modal.show(EditTagModal, { primary: true })}>
                Create primary tag
              </Button>
            </FormSection>

            <FormSection className="TagGroup TagGroup--secondary" label="Secondary tags">
              <ul className="TagList TagList--secondary">
                {tags
                  .filter((tag) => tag.position() === null)
                  .sort((a, b) => a.name().localeCompare(b.name()))
                  .map(tagItem)}
              </ul>
              <Button className="Button TagList-button" icon="fas fa-plus" onclick={() => app.modal.show(EditTagModal, { primary: false })}>
                Create secondary tag
              </Button>
            </FormSection>
          </FormSectionGroup>
        </div>
      </div>
    );
  }

  /**
   * The settings tab: the four count settings, saved with the page's
   * own settings streams.
   */
  settingsContent() {
    return (
      <div className="ExtensionPage-settings TagSettings">
        <Form className="AdminPage-settingsForm AdminPage-settingsForm--sectioned">
          {this.settingsItems().toArray()}
          <div className="Form-group Form-controls">
            {this.submitButton()}
            {this.resetButton()}
          </div>
        </Form>
      </div>
    );
  }

  /**
   * The settings on the Settings tab.
   */
  settingsItems() {
    const items = new ItemList();

    const primaryLabel = 'Primary tags';
    const secondaryLabel = 'Secondary tags';

    const minPrimaryTags = this.setting('flarum-tags.min_primary_tags', 0, primaryLabel);
    const maxPrimaryTags = this.setting('flarum-tags.max_primary_tags', 0, primaryLabel);

    const minSecondaryTags = this.setting('flarum-tags.min_secondary_tags', 0, secondaryLabel);
    const maxSecondaryTags = this.setting('flarum-tags.max_secondary_tags', 0, secondaryLabel);

    items.add(
      'requirements',
      <div className="Form-group">
        <label>{primaryLabel}</label>
        <div className="helpText">How many primary tags a discussion must and may carry.</div>
        <div className="TagSettings-rangeInput">
          <input
            className="FormControl"
            type="number"
            min="0"
            value={minPrimaryTags()}
            oninput={this.setMinTags.bind(this, minPrimaryTags, maxPrimaryTags)}
          />
          <span className="TagSettings-rangeSeparator">to</span>
          <input className="FormControl" type="number" min={minPrimaryTags()} bidi={maxPrimaryTags} />
        </div>
      </div>,
      100
    );

    // Upstream's `addTagChangePermission` puts this on the PERMISSION GRID,
    // as a `<SettingDropdown key="allow_tag_change">`. This port has no tag
    // section on the grid, so the control lives on the extension's own page —
    // but the KEY is upstream's flat one, not a `flarum-tags.`-prefixed key,
    // because the server reads the flat name (`api.go`'s
    // `allowTagChangeSetting`) and the admin payload publishes it there too.
    //
    // The options and their values are upstream's. The default is "0"
    // (never), which is also the server's fallback: an unset setting permits
    // nothing, and a setting that silently permitted everything would be a
    // hole.
    items.add(
      'tag-change',
      <div className="Form-group">
        <label>Allow tag change</label>
        <div className="helpText">When an author may still change a discussion’s tags after posting it.</div>
        <select className="FormControl TagSettings-select" bidi={this.setting('allow_tag_change', '0')}>
          <option value="-1">Allow indefinitely</option>
          <option value="10">Allow for 10 minutes</option>
          <option value="reply">Allow until the first reply</option>
          <option value="0">Never</option>
        </select>
      </div>,
      90
    );

    items.add(
      'requirements-secondary',
      <div className="Form-group">
        <label>{secondaryLabel}</label>
        <div className="helpText">How many secondary tags a discussion must and may carry.</div>
        <div className="TagSettings-rangeInput">
          <input
            className="FormControl"
            type="number"
            min="0"
            value={minSecondaryTags()}
            oninput={this.setMinTags.bind(this, minSecondaryTags, maxSecondaryTags)}
          />
          <span className="TagSettings-rangeSeparator">to</span>
          <input className="FormControl" type="number" min={minSecondaryTags()} bidi={maxSecondaryTags} />
        </div>
      </div>,
      100
    );

    return items;
  }

  /**
   * Raise the maximum when the minimum passes it.
   *
   * The rule is a RANGE, so a minimum above the maximum would be a set
   * no discussion could satisfy — and the server would refuse every
   * tag set.
   */
  setMinTags(minTags, maxTags, e) {
    const value = parseInt(e.target.value, 10);

    if (isNaN(value)) return;

    minTags(value);
    maxTags(Math.max(value, maxTags()));
  }

  /**
   * Make the tree sortable once it is in the DOM.
   */
  onListOnCreate(vnode) {
    if (!this.sortable) return;

    this.$('.TagList')
      .get()
      .map((e) => {
        this.sortable.create(e, {
          group: 'tags',
          // Secondary tags have no stored order: they are always listed
          // by name. They can still be dragged to and from the other
          // lists.
          sort: !e.classList.contains('TagList--secondary'),
          delay: 50,
          delayOnTouchOnly: true,
          touchStartThreshold: 5,
          animation: 150,
          swapThreshold: 0.65,
          dragClass: 'TagListItem--dragging',
          ghostClass: 'TagListItem--ghost',
          onSort: this.onSortUpdate.bind(this),
        });
      });
  }

  /**
   * Persist a new arrangement, and mirror it into the store.
   *
   * The store half is not cosmetic. The tree renders from the STORE, and the
   * server answers the reorder with a 204 — so a redraw without the local
   * update would render the arrangement the page LOADED with, and the tag
   * would snap back to where it came from even though the write succeeded.
   * Upstream updates the store for the same reason (`TagsPage.onSortUpdate`).
   */
  onSortUpdate(e) {
    // A tag dragged from the primary list into the "Secondary tags" one is
    // UNSET: it has no position and no parent. The payload below does not
    // mention it (it is not in `.TagList--primary` any more), and the server
    // treats silence as "nowhere" — so the local copy has to say the same or
    // the redraw puts it back.
    if (e.from instanceof HTMLOListElement && e.to instanceof HTMLUListElement) {
      const moved = app.store.getById('tags', e.item.getAttribute('data-id'));

      if (moved) {
        moved.pushData({ attributes: { position: null, isChild: false }, relationships: { parent: null } });
      }
    }

    const order = [];

    this.$('.TagList--primary > li')
      .map(function () {
        order.push({
          id: this.getAttribute('data-id'),
          children: Array.from(this.querySelectorAll('.TagListItem-children > li')).map((child) => child.getAttribute('data-id')),
        });
      })
      .get();

    // The same arrangement, applied to the store.
    order.forEach((entry, i) => {
      const parent = app.store.getById('tags', entry.id);

      if (!parent) return;

      parent.pushData({ attributes: { position: i, isChild: false }, relationships: { parent: null } });

      entry.children.forEach((childId, j) => {
        const child = app.store.getById('tags', childId);

        if (!child) return;

        child.pushData({ attributes: { position: j, isChild: true }, relationships: { parent } });
      });
    });

    app.request({
      url: app.forum.attribute('apiUrl') + '/tags/order',
      method: 'POST',
      body: { order },
    });

    this.forcedRefreshKey++;
    m.redraw();
  }
}
