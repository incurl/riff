/**
 * EVERY KEY THE CLIENT ASKS FOR MUST EXIST IN A CATALOGUE THE CLIENT LOADS.
 *
 * A `trans()` call whose key no catalogue carries renders the RAW KEY — the
 * label reads `core.forum.discussion.viewing_count` instead of "3 viewing".
 * Nothing errors, the console stays clean, and the element is still there:
 * the same silent-wrong-output class this repo keeps finding.
 *
 * Three ways it happens, all of them real here:
 *
 *  - the key names a namespace the CLIENT never receives. Upstream's live
 *    viewing strings live in `core.views.*`, which is a SERVER-side namespace
 *    (upstream renders the hero on the server) and is filtered out of both
 *    bundles, so a client component asking for one gets the raw key;
 *
 *  - the key's SPELLING does not exist at all — `core.forum.discussion.…`
 *    when the catalogue says `core.views.discussion.…`;
 *
 *  - the extension has no catalogue of its own. The shell adds the core
 *    catalogue plus the active locale's, and NEITHER carries an extension's
 *    namespace, so every `trans()` in an extension without a catalogue
 *    renders its raw key.
 *
 * So this test asks the CATALOGUES what they carry and asks the SOURCE what
 * it asks for, and requires the two to agree.
 *
 * It reads the catalogues from the SOURCE tree rather than the built bundles,
 * so it runs without a frontend build; the built bundles are checked by the
 * Go-side test instead.
 */
const fs = require('fs');
const path = require('path');
const { execSync } = require('child_process');

const { flatten, filterForFrontend } = require('../locale-compile.cjs');

// `__dirname` is `packages/core/src`, so the core package is two levels up
// and the sibling plugin packages are three.
const CORE = path.join(__dirname, '..');
const PLUGINS = path.join(CORE, '..', 'plugins');

// **THE PLUGIN CATALOGUES LIVE IN THE GO TREE, NOT BESIDE THEIR BUNDLE.**
// `pb/flarum/plugins/<name>/locale/*.yml` holds the catalogue for the
// extension whose bundle is `packages/plugins/<name>/js/` — the polls
// extension is the case that established it, and the rest followed. A test
// that only looked at the frontend tree would read the extensions as having
// no catalogue at all.
const GO_PLUGINS = path.join(CORE, '..', '..', '..', 'plugins');

/**
 * Every catalogue the CLIENT can receive, flattened.
 *
 * The core's `core.yml` and `validation.yml`, plus every extension's
 * catalogue — an extension's keys reach the client through its own
 * `Locale` bundle, and the shell loads it before the extension's code.
 *
 * **BOTH FRONTENDS COUNT.** The forum app and the admin app are the same SPA
 * with a different entry bundle, so a key is satisfied if EITHER bundle
 * carries it: the `core.admin.*` keys are in the admin bundle and the
 * `core.forum.*` ones in the forum bundle, and the forum app never asks for
 * an admin key (it does not ship the admin screens).
 */
function clientCatalogues() {
  const keys = new Set();

  const add = (file) => {
    if (!fs.existsSync(file)) return;
    // eslint-disable-next-line global-require, import/no-dynamic-require
    const yaml = require(require.resolve('js-yaml', { paths: [CORE] }));
    const document = yaml.load(fs.readFileSync(file, 'utf8'));
    if (!document || typeof document !== 'object') return;
    for (const [id, value] of Object.entries(flatten(document))) {
      // The frontend filter is what decides whether a key reaches the
      // client, so the same rule is applied here — for BOTH frontends.
      const inForum = id.includes('.forum.') || id.includes('.lib.');
      const inAdmin = id.includes('.admin.') || id.includes('.lib.');
      if (inForum || inAdmin) keys.add(id);
    }
  };

  add(path.join(CORE, 'locale', 'core.yml'));
  add(path.join(CORE, 'locale', 'validation.yml'));

  for (const plugin of fs.existsSync(PLUGINS) ? fs.readdirSync(PLUGINS) : []) {
    const localeDir = path.join(PLUGINS, plugin, 'locale');
    if (!fs.existsSync(localeDir)) continue;
    for (const file of fs.readdirSync(localeDir)) {
      if (!file.endsWith('.yml')) continue;
      add(path.join(localeDir, file));
    }
  }

  // The Go tree's plugin catalogues: the extensions' own, and the language
  // packs' (which override them).
  for (const plugin of fs.existsSync(GO_PLUGINS) ? fs.readdirSync(GO_PLUGINS) : []) {
    const localeDir = path.join(GO_PLUGINS, plugin, 'locale');
    if (!fs.existsSync(localeDir)) continue;
    for (const file of fs.readdirSync(localeDir)) {
      if (!file.endsWith('.yml')) continue;
      add(path.join(localeDir, file));
    }
  }

  return keys;
}

/**
 * Every literal key the client's `trans()` calls name.
 *
 * The source is read with its comments stripped, because a key inside a
 * JSDoc block is upstream's documentation and not a request: upstream's
 * `AdminPage.tsx` documents the extension page registration with an
 * `acme.admin.*` example, and a grep cannot tell a comment from code.
 */
function askedKeys() {
  const files = execSync(
    `find "${path.join(CORE, 'src')}" "${PLUGINS}" -type f \\( -name '*.ts' -o -name '*.tsx' -o -name '*.js' \\) -not -path '*/dist/*'`,
    { encoding: 'utf8' }
  )
    .split('\n')
    .filter(Boolean);

  const keys = new Set();

  for (const file of files) {
    const source = fs.readFileSync(file, 'utf8');

    // A block comment, then the remainder of each line after a `//`.
    const withoutBlocks = source.replace(/\/\*[\s\S]*?\*\//g, '');

    for (const line of withoutBlocks.split('\n')) {
      const code = line.split('//')[0];

      // **THE KEY PATTERN CARRIES THE HYPHEN.** A namespace with one in it
      // — `flarum-nicknames`, `flarum-mentions`, `flarum-subscriptions` —
      // was matched by NO pattern that excluded it, so every key in those
      // extensions was SKIPPED: the check reported "every key the client
      // asks for is in a catalogue" while never having looked at a third
      // of the extensions. A misspelled key in one of them rendered as its
      // raw key with the test green.
      for (const match of code.matchAll(/trans\(\s*'([a-z0-9_.-]+)'\s*([+)])?/g)) {
        const key = match[1];
        // A key built by concatenation (`'core.foo.' + bar`) is not a literal
        // key: the caller assembles the rest. The family's members are
        // checked against the catalogue separately.
        if (match[2] === '+') continue;
        keys.add(key);
      }
    }
  }

  return keys;
}

describe('the client translation keys', () => {
  it('every literal key the client asks for is in a catalogue the client loads', () => {
    const have = clientCatalogues();
    const asked = askedKeys();

    const missing = [...asked].filter((key) => !have.has(key)).sort();

    expect(missing).toEqual([]);
  });

  it('the viewers badge asks for a key the client catalogue carries', () => {
    // The regression this file exists for. The badge asked for
    // `core.forum.discussion.viewing_count`, which no catalogue has: the
    // strings live in the server-side `core.views.*` namespace, and the
    // `core.forum.discussion.*` spelling does not exist at all.
    const have = clientCatalogues();

    expect(have.has('core.forum.viewers_badge.viewing_count')).toBe(true);
    expect(have.has('core.forum.viewers_badge.viewing_one')).toBe(true);
  });

  it('the mentions extension has a catalogue of its own', () => {
    // An extension's keys reach the client only through its own `Locale`
    // bundle. The mentions extension shipped none, so its notification's
    // text rendered as its raw key.
    const have = clientCatalogues();

    expect(have.has('flarum-mentions.forum.notifications.user_mentioned_text')).toBe(true);
  });

  it('the subscriptions extension has a catalogue of its own', () => {
    // An extension's keys reach the client only through its own `Locale`
    // bundle. The subscriptions extension ships one, because its badge,
    // its follow button and its notification all ask for
    // `flarum-subscriptions.forum.…` keys — and the shell adds the core
    // catalogue plus the ACTIVE locale's, neither of which carries an
    // extension's namespace.
    const have = clientCatalogues();

    expect(have.has('flarum-subscriptions.forum.badge.following_tooltip')).toBe(true);
    expect(have.has('flarum-subscriptions.forum.badge.ignoring_tooltip')).toBe(true);
    expect(have.has('flarum-subscriptions.forum.discussion_controls.follow_button')).toBe(true);
    expect(have.has('flarum-subscriptions.forum.discussion_controls.unfollow_button')).toBe(true);
    expect(have.has('flarum-subscriptions.forum.discussion_controls.unignore_button')).toBe(true);
    expect(have.has('flarum-subscriptions.forum.notifications.new_post_text')).toBe(true);
    expect(have.has('flarum-subscriptions.forum.settings.notify_new_post_label')).toBe(true);
  });

  it('the posts sort control has the accessible label it asks for', () => {
    const have = clientCatalogues();

    expect(have.has('core.forum.posts_sort.toggle_dropdown_accessible_label')).toBe(true);
  });
});
