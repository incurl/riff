// The tag list is the APPLICATION's.
//
// Upstream hangs the state on the application — `app.tagList = new
// TagListState()` — in BOTH initialisers, and every reader of the tag
// list goes through it.
//
// The two bundles are two APPLICATIONS (the forum one and the admin one),
// so each needs its own state: a state shared across two applications
// would carry one application's loaded-includes into the other's.
//
// The three things pinned here are the three a reader's click depends on:
//
//   - the forum bundle sets the state;
//   - the admin bundle sets the state;
//   - the shared helper reads the state — so the ONE list is the one the
//     state holds.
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

describe('the tag list wiring', () => {
  it('the forum bundle sets the state on the application', () => {
    const source = readSource('forum.js');

    expect(source).toMatch(/app\.tagList = new TagListState\(\)/);
  });

  it('the admin bundle sets the state on the application', () => {
    const source = readSource('admin.js');

    // The admin application is a DIFFERENT application with its own
    // `window.app`, so it needs its own state.
    expect(source).toMatch(/app\.tagList = new TagListState\(\)/);
  });

  it('the shared helper reads the state', () => {
    const source = readSource('helpers.js');

    // The helper is the ONE place the forum reads the list from, and it
    // must go through the state — a second request for the same rows is
    // the cost the state exists to remove.
    expect(source).toMatch(/app\.tagList\.load\(/);
  });

  it('the helper does not issue its own request', () => {
    const source = readSource('helpers.js');

    // The old helper asked the API for the tags itself. The state does
    // that now, through the store — and the store is what the rest of the
    // forum reads.
    expect(source).not.toMatch(/app\.request\(\{ url: app\.forum\.attribute\('apiUrl'\) \+ '\/tags' \}\)/);
  });

  it('the admin page reads the state too', () => {
    const source = readSource('admin/TagsPage.js');

    // The admin page had its own request; it shares the list now.
    expect(source).toMatch(/app\.tagList\.load\(/);
  });
});
