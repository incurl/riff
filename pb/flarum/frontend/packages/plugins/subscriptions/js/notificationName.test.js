// The name in a notification is the DISPLAY name, not the login handle.
//
// Flarum's translator has a `preprocessParameters` step: a `user` parameter
// is turned into the `{username}` the catalogue asks for, and it is filled
// with `username(user)`, which is `user.displayName()`. A component that
// passes `user.username()` instead bypasses that step and renders the LOGIN
// HANDLE — a reader whose display name is "Ada Lovelace" appears as "adal".
//
// This is asserted at the SOURCE level because the mechanism lives in the
// translator, not in the plugin: the plugin's only obligation is to hand the
// MODEL over. The behaviour itself is driven end to end by the forum smoke
// (`scripts/smoke/forum_smoke.mjs`), which reads the rendered row.
const fs = require('fs');
const path = require('path');

/** The repo root, found by walking up from this file. */
function repoRoot() {
  let dir = __dirname;

  for (;;) {
    if (fs.existsSync(path.join(dir, 'pb', 'flarum', 'frontend'))) return dir;

    const parent = path.dirname(dir);
    if (parent === dir) throw new Error('could not find the repository root');
    dir = parent;
  }
}

const ROOT = repoRoot();

/** Read a plugin's forum bundle source. */
function pluginSource(plugin) {
  return fs.readFileSync(path.join(ROOT, 'pb', 'flarum', 'frontend', 'packages', 'plugins', plugin, 'js', 'forum.js'), 'utf8');
}

describe('the name in a notification', () => {
  for (const plugin of ['subscriptions', 'mentions', 'likes']) {
    it(`${plugin} hands the translator the user MODEL`, () => {
      const source = pluginSource(plugin);

      // The model, so the translator derives the display name.
      expect(source).toMatch(/trans\([^)]*\{\s*user\s*[,}]/s);

      // Never the handle: that is the bug this file exists for.
      expect(source).not.toMatch(/username:\s*user\.username\(\)/);
    });
  }

  it('the translator turns a `user` parameter into the display name', () => {
    // Upstream's own step, in this port's `Translator.preprocessParameters`.
    const source = fs.readFileSync(
      path.join(ROOT, 'pb', 'flarum', 'frontend', 'packages', 'core', 'src', 'common', 'Translator.tsx'),
      'utf8'
    );

    expect(source).toMatch(/if \('user' in parameters\)/);
    expect(source).toMatch(/parameters\.username = username\(user\)/);
  });

  it('the username helper reads displayName', () => {
    const source = fs.readFileSync(
      path.join(ROOT, 'pb', 'flarum', 'frontend', 'packages', 'core', 'src', 'common', 'helpers', 'username.tsx'),
      'utf8'
    );

    expect(source).toMatch(/user\.displayName\(\)/);
  });
});
