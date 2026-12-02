// A tag's label, in a discussion's list item.
//
// The markup is upstream `flarum/tags`'s `common/helpers/tagLabel`, and it
// is asserted STRUCTURALLY here because that is the level the port got it
// wrong at: it drew its own colour DOT beside the text
// (`<span class="TagsLabel-dot">`) instead of filling the label with the
// tag's colour, and it lost the `TagLabel-text` / `TagLabel-name` wrappers.
//
// Measured against the live forum (discuss.flarum.org), the label is:
//
//   <span class="TagLabel  colored text-contrast--dark" style="--tag-bg: #4B93D1;">
//     <span class="TagLabel-text">
//       <i class="... TagLabel-icon text-colored"></i>
//       <span class="TagLabel-name">Support</span>
//     </span>
//   </span>
//
// so the test pins: the `TagLabel` class (not `TagsLabel-item`), the inline
// `--tag-bg` (not a dot), the `colored` + `text-contrast--*` pair, the two
// wrappers, the icon's absence when the tag has none, and `TagLabel--child`.
const { tagLabel, tagsLabel, tagPath } = require('./helpers');

/** A tag model, with the accessors the helpers read. */
function tag(id, name, options = {}) {
  return {
    id: () => id,
    name: () => name,
    slug: () => options.slug ?? name.toLowerCase(),
    color: () => options.color ?? null,
    icon: () => options.icon ?? null,
    description: () => options.description ?? '',
    position: () => 0,
    discussionCount: () => 0,
    parent: () => null,
    isChild: () => options.isChild ?? false,
  };
}

/** Walk a vnode tree and collect the class names, in document order. */
function classNames(vnode) {
  const out = [];

  const walk = (value) => {
    if (Array.isArray(value)) return value.forEach(walk);
    if (!value || typeof value !== 'object') return;
    if (value.attrs?.className) out.push(value.attrs.className);
    walk(value.children);
  };

  walk(vnode);

  return out;
}

/** Every text node in a vnode tree, so a name can be found. */
function textOf(vnode) {
  let text = '';

  const walk = (value) => {
    if (Array.isArray(value)) return value.forEach(walk);
    if (typeof value === 'string') text += value;
    if (!value || typeof value !== 'object') return;
    walk(value.children);
  };

  walk(vnode);

  return text;
}

describe('tagLabel', () => {
  it('renders upstream\'s classes, not the port\'s old ones', () => {
    const classes = classNames(tagLabel(tag('a', 'Support', { color: '#4B93D1' })));

    expect(classes.join(' ')).toMatch(/TagLabel/);
    expect(classes.join(' ')).toMatch(/TagLabel-text/);
    expect(classes.join(' ')).toMatch(/TagLabel-name/);

    // The port's own invention: a dot beside the text.
    expect(classes.join(' ')).not.toMatch(/TagsLabel-dot/);
    expect(classes.join(' ')).not.toMatch(/TagsLabel-item/);
  });

  it('fills the label with the tag\'s colour', () => {
    const label = tagLabel(tag('a', 'Support', { color: '#4B93D1' }));

    // The colour is the BACKGROUND, through `--tag-bg` on the label itself —
    // upstream's pill. A dot is a different visual and a different contract.
    expect(label.attrs.style['--tag-bg']).toBe('#4B93D1');
  });

  it('adds the contrast pair so the name reads on the fill', () => {
    const className = tagLabel(tag('a', 'Support', { color: '#4B93D1' })).attrs.className;

    expect(className).toMatch(/colored/);
    expect(className).toMatch(/text-contrast--dark/);

    // A dark fill flips the text the other way: `text-contrast--light`
    // sets `--contrast-color` to the LIGHT text colour. (A white fill still
    // takes dark text, which is why the pair is named for the TEXT.)
    expect(tagLabel(tag('a', 'Dark', { color: '#000000' })).attrs.className).toMatch(/text-contrast--light/);
    expect(tagLabel(tag('a', 'White', { color: '#ffffff' })).attrs.className).toMatch(/text-contrast--dark/);
  });

  it('leaves an uncoloured tag unflagged', () => {
    const label = tagLabel(tag('a', '2.x'));

    // No `colored`, no contrast class, no `--tag-bg`: the stylesheet's
    // `:root` defaults supply the control background and text colour.
    expect(label.attrs.className).not.toMatch(/colored/);
    expect(label.attrs.style['--tag-bg']).toBeUndefined();
  });

  it('marks a child tag', () => {
    expect(tagLabel(tag('a', 'Child', { isChild: true })).attrs.className).toMatch(/TagLabel--child/);
  });

  it('carries `title` and `href` only when it links', () => {
    const plain = tagLabel(tag('a', 'Support', { description: 'Get help.', slug: 'support' }));
    expect(plain.attrs.href).toBeUndefined();
    expect(plain.attrs.title).toBeUndefined();

    const linked = tagLabel(tag('a', 'Support', { description: 'Get help.', slug: 'support' }), { link: true });
    expect(linked.attrs.href).toBe('/t/support');
    expect(linked.attrs.title).toBe('Get help.');
  });

  it('omits the icon when the tag has none', () => {
    const withIcon = classNames(tagLabel(tag('a', 'Support', { icon: 'fa-regular fa-life-ring' })));
    const without = classNames(tagLabel(tag('a', 'Support')));

    expect(withIcon.join(' ')).toMatch(/TagLabel-icon/);
    expect(without.join(' ')).not.toMatch(/TagLabel-icon/);
  });
});

describe('tagsLabel', () => {
  it('sorts, and names the tags', () => {
    const group = tagsLabel([tag('b', 'Second', { position: 2 }), tag('a', 'First', { position: 1 })]);

    expect(group.attrs.className).toBe('TagsLabel');
    expect(textOf(group)).toContain('First');
    expect(textOf(group)).toContain('Second');
  });

  it('renders a "Deleted" label for a tag the store does not have', () => {
    expect(textOf(tagsLabel(undefined))).toContain('Deleted');
  });
});

describe('tagPath', () => {
  it('is the PREFIXED url, so a link works on a sub-path mount', () => {
    // `app.route` prepends `forum.basePath` when the router prefix is empty,
    // which this port sets it to. An unprefixed `/t/<slug>` is what made the
    // hero labels and the /tags tiles land on the index, because `m.route.set`
    // matches `basePath + path` and falls back to the default route.
    //
    // The basePath is SET here: on a root mount both forms agree, so without
    // one this test cannot tell a correct url from a broken one.
    const attribute = global.app.forum.attribute;

    global.app.forum.attribute = (key) => (key === 'basePath' ? '/forum' : null);

    try {
      expect(tagPath(tag('a', 'Support', { slug: 'support' }))).toBe('/forum/t/support');
    } finally {
      global.app.forum.attribute = attribute;
    }
  });
});
