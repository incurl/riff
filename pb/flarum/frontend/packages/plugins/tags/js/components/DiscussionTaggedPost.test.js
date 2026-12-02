// The post that records that a discussion's tags changed.
//
// `description()` builds its answer out of VNODES — the added group, the
// removed group — and an earlier version rendered `<span>{parts.join(' ')}</span>`.
// `Array.prototype.join` stringifies each element, and `String(vnode)` is
// "[object Object]", so the event post showed a literal "[object Object]"
// where the tag labels belong: no error, no failed request, a clean console.
//
// So this test asserts on the VNODE SHAPE, which is the level the mistake
// happened at: the children must be vnode objects (and, between two groups,
// a text space), never a stringified object.

const DiscussionTaggedPost = require('./DiscussionTaggedPost').default;

// The component imports `flarum/forum/app`, so the REAL application is the
// one `helpers.js` reaches through the common proxy. Its route table is empty
// until `bootExtensions` runs — which no unit test does — so the route the
// tags extension registers is declared here. Without it `tagPath` throws
// "Route 'tag' does not exist".
require('flarum/forum/app').default.routes.tag = { path: '/t/:tags' };

// Only the accessors `sortTags`, `tagLabel` and `tagIcon` read.
function tag(id, name, options = {}) {
  return {
    id: () => id,
    name: () => name,
    slug: () => name.toLowerCase(),
    color: () => options.color || null,
    icon: () => options.icon || null,
    description: () => '',
    position: () => ('position' in options ? options.position : 0),
    discussionCount: () => 0,
    parent: () => null,
    // `tagLabel` reads this to add upstream's `TagLabel--child` class.
    isChild: () => options.isChild || false,
  };
}

// `description()` reads only `tagsAdded` / `tagsRemoved`, so the prototype
// method is called with a stub `this` — mounting the component would need a
// booted application and a router, and none of that is under test here.
function descriptionOf(tagsAdded, tagsRemoved) {
  return DiscussionTaggedPost.prototype.description.call({ tagsAdded, tagsRemoved });
}

// Every child, flattened, so neither a nested array nor a text vnode can hide
// a stringified object. Mithril wraps a literal text child in a `#` vnode, so
// those are unwrapped to the text they carry.
function children(vnode) {
  const flat = [];
  const walk = (value) => {
    if (Array.isArray(value)) {
      value.forEach(walk);
      return;
    }
    if (value && typeof value === 'object' && value.tag === '#') {
      walk(value.children);
      return;
    }
    flat.push(value);
  };
  walk(vnode.children);
  return flat;
}

describe('DiscussionTaggedPost.description', () => {
  it('renders the added group as an element, not as "[object Object]"', () => {
    const vnode = descriptionOf([tag('a', 'news')], []);

    const strings = children(vnode).filter((child) => typeof child === 'string');
    expect(strings.join('')).not.toContain('[object Object]');

    // The group itself survives as a vnode.
    expect(children(vnode).some((child) => typeof child === 'object' && child && child.tag)).toBe(true);
  });

  it('keeps both groups when tags were added and removed', () => {
    const vnode = descriptionOf([tag('a', 'news')], [tag('b', 'guides')]);

    const flat = children(vnode);
    const elements = flat.filter((child) => child && typeof child === 'object' && child.attrs);

    expect(elements).toHaveLength(2);
    expect(elements[0].attrs.className).toBe('DiscussionTaggedPost-added');
    expect(elements[1].attrs.className).toBe('DiscussionTaggedPost-removed');

    // Exactly one separator, and it is a real space rather than a join. (A
    // `flat.join('')` here would repeat the very mistake under test.)
    expect(flat.filter((child) => typeof child === 'string')).toEqual([' ']);
    expect(elements.map((child) => child.tag)).toEqual(['span', 'span']);
  });

  it('never stringifies a vnode', () => {
    const vnode = descriptionOf([tag('a', 'news')], [tag('b', 'guides')]);

    expect(children(vnode).some((child) => typeof child === 'string' && child.includes('[object'))).toBe(false);
  });

  it('answers with a plain sentence when neither group resolved', () => {
    // A tag deleted since the post was written resolves to nothing; the post
    // still has to say something true.
    const vnode = descriptionOf([], []);

    expect(children(vnode)).toEqual(["The discussion's tags were updated."]);
  });
});
