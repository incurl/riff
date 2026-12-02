// The tag list in the index sidebar.
//
// It is upstream `flarum/tags`'s `js/src/forum/addTagList.js`, and it is
// the extension's homepage surface: the taxonomy as navigation, rather
// than a page the reader has to know the URL of.
//
// The five things pinned here are the five a reader's click depends on:
//
//   - the "Tags" link to the taxonomy page;
//   - the SEPARATOR that divides it from the ordinary navigation;
//   - the POSITIONED tags (the primary ones);
//   - the UNPLACED ones (the cloud), by discussion count, capped at three;
//   - the "More…" link, which appears only when there are MORE unplaced
//     tags than the three that fit.
//
// The last one is upstream's own arithmetic and it is easy to get wrong:
// `more.splice(0, 3)` REMOVES the three it returns, so the test is on
// what is LEFT.
const fs = require('fs');
const path = require('path');

// The extension's own source tree — this file sits in it.
const PLUGIN = __dirname;

/**
 * Read a source file from the extension.
 */
function readSource(file) {
  return fs.readFileSync(path.join(PLUGIN, file), 'utf8');
}

describe('the sidebar tag list', () => {
  it('is registered by the forum bundle', () => {
    const source = readSource('forum.js');

    expect(source).toMatch(/import addTagList from '\.\/addTagList'/);
    expect(source).toMatch(/addTagList\(\)/);
  });

  it('extends the index sidebar\'s navItems', () => {
    const source = readSource('addTagList.js');

    // `navItems` is where upstream puts it, and where the core's
    // "All Discussions" link lives.
    expect(source).toMatch(/extend\(IndexSidebar\.prototype, 'navItems'/);
  });

  it('offers the taxonomy page and a separator', () => {
    const source = readSource('addTagList.js');

    expect(source).toMatch(/href=\{app\.route\('tags'\)\}/);
    expect(source).toMatch(/items\.add\('separator', <Separator \/>/);
  });

  it('lists the positioned tags and the unplaced ones', () => {
    const source = readSource('addTagList.js');

    // The positioned ones are the primary tags; the unplaced ones are a
    // CLOUD, sorted by discussion count.
    expect(source).toMatch(/tag\.position\(\) !== null/);
    expect(source).toMatch(/tag\.position\(\) === null/);
    expect(source).toMatch(/b\.discussionCount\(\) - a\.discussionCount\(\)/);
  });

  it('caps the cloud at three and links the rest', () => {
    const source = readSource('addTagList.js');

    expect(source).toMatch(/more\.splice\(0, 3\)/);
    expect(source).toMatch(/items\.add\('moreTags'/);
  });

  it('uses upstream\'s labels, character for character', () => {
    const list = readSource('addTagList.js');
    const link = readSource('components/TagLinkButton.js');

    // Upstream's catalogue (flarum/tags 2.x, locale/en.yml):
    //
    //   index:
    //     more_link: More...
    //     tags_link: => flarum-tags.ref.tags   (which is "Tags")
    //     untagged_link: Untagged
    //
    // "More..." is THREE ASCII DOTS, not the single ellipsis character
    // "…" — a Unicode ellipsis is a different string to a reader, and the
    // live forum renders the ASCII one.
    expect(list).toMatch(/>More\.\.\.<\/LinkButton>/);
    expect(list).not.toMatch(/More…/);

    // The "Tags" label sits on its own line, so the match is
    // whitespace-tolerant.
    expect(list).toMatch(/>\s*Tags\s*<\/LinkButton>/);
    expect(link).toMatch(/'Untagged'/);
  });

  it('suppresses the list on the taxonomy page', () => {
    const list = readSource('addTagList.js');
    const page = readSource('components/TagsIndexPage.js');

    // The page IS the list, so the sidebar must not repeat it.
    expect(list).toMatch(/app\.current\.get\('noTagsList'\)/);
    expect(page).toMatch(/app\.current\.set\('noTagsList', true\)/);
  });

  it('the tag link computes its route in a STATIC initAttrs', () => {
    const source = readSource('components/TagLinkButton.js');

    // The core calls the STATIC `Component.initAttrs(attrs)` when a
    // component is created. An instance method of the same name is never
    // called — so the route was never computed and every tag link
    // rendered with an EMPTY href: the names appeared in the sidebar and
    // none of them went anywhere.
    expect(source).toMatch(/static initAttrs\(attrs\)/);
    expect(source).toMatch(/attrs\.route = app\.route\('tag', attrs\.params\)/);
  });

  it('the tag link returns its contents as an ItemList', () => {
    const source = readSource('components/TagLinkButton.js');

    // The view calls `.toArray()` on the result, and an ARRAY has no
    // `toArray` method — the whole sidebar render throws and the tag list
    // never appears.
    expect(source).toMatch(/linkItems\(tag\)[\s\S]*new ItemList\(\)/);
    expect(source).toMatch(/this\.linkItems\(tag\)\.toArray\(\)/);
  });
});
