// The "Tags" home-page option.
//
// The option is a PATH, and the path is what the Basics page stores in the
// `default_route` setting — and what the forum document publishes as
// `defaultRoute`, which the application matches against the ROUTES to
// decide which one becomes the forum's front page.
//
// **A PATH THAT DOES NOT NAME A ROUTE IS A DEAD OPTION.** The Basics page
// would offer it, the administrator would pick it, and the forum would
// fall back to the index page — with no error anywhere. So the path is
// pinned against the route the extension registers.
const fs = require('fs');
const path = require('path');

// The extension's own source tree.
const PLUGIN = path.join(__dirname, '..');

/**
 * Read a source file from the extension.
 */
function readSource(file) {
  return fs.readFileSync(path.join(PLUGIN, file), 'utf8');
}

describe('the tags home-page option', () => {
  it('offers the /tags path', () => {
    const source = readSource('admin/addTagsHomePageOption.js');

    // The option's key, its path and its label.
    expect(source).toMatch(/items\.add\('tags'/);
    expect(source).toMatch(/path: '\/tags'/);
  });

  it('names the path the extension ROUTES', () => {
    // The route is registered by the forum bundle, and the option is
    // registered by the admin one — two files, one path. If they drift,
    // the option is dead.
    const option = readSource('admin/addTagsHomePageOption.js');
    const routes = readSource('forum.js');

    const optionPath = option.match(/path: '([^']+)'/)[1];
    const routePath = routes.match(/\.add\('tags', '([^']+)'/)[1];

    expect(optionPath).toBe(routePath);
  });

  it('extends the Basics page\'s homePageItems', () => {
    const source = readSource('admin/addTagsHomePageOption.js');

    // The core's BasicsPage collects the options through this extender —
    // it is the only place a home-page option can be added.
    expect(source).toMatch(/extend\(BasicsPage, 'homePageItems'/);
  });

  it('does not ask for a translation key no catalogue carries', () => {
    const source = readSource('admin/addTagsHomePageOption.js');

    // Upstream asks for `flarum-tags.admin.basics.tags_label`, and the
    // language packs carry it — but the CORE's English catalogue does
    // not, because this port vendors no upstream extension locale files.
    // A `trans()` call would therefore render the raw key in English.
    expect(source).not.toMatch(/app\.translator\.trans\(/);
  });
});
