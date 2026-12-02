// The Nicknames extension's front end.
//
// The three things pinned here are the three a reader's click depends on:
//
//   - the nickname controls are gated on the DRIVER: with the driver off
//     the nickname is a column nobody sees, and a form that asked for
//     one would ask for something the server refuses;
//   - the account's own `canEditNickname` decides whether the button is
//     offered — the same flag the write path asks, so the control is
//     never offered where the save would be refused;
//   - the save goes through the ACCOUNT'S OWN UPDATE, because that is
//     where upstream's nickname is written.
const fs = require('fs');
const path = require('path');

/** The extension's own source tree — this file sits in it. */
const PLUGIN = __dirname;

/**
 * Read a source file from the extension.
 */
function readSource(file) {
  return fs.readFileSync(path.join(PLUGIN, file), 'utf8');
}

describe('the nicknames front end', () => {
  it('registers the canEditNickname model attribute', () => {
    const source = readSource('forum.js');

    // Upstream registers it as a model attribute; without the
    // registration `user.canEditNickname()` is not a method and the
    // button's condition throws.
    expect(source).toMatch(/new Extend\.Model\(User\)\.attribute\('canEditNickname'\)/);
  });

  it('gates every nickname control on the driver', () => {
    const source = readSource('forum.js');

    // The driver check, once per control: the settings-page button, the
    // admin form's field, the admin form's data, and the field's own
    // check.
    const checks = source.match(/displayNameDriver'\)\s*!==\s*'nickname'/g) || [];

    expect(checks.length).toBeGreaterThanOrEqual(3);
  });

  it('does not extend the sign-up form', () => {
    const source = readSource('forum.js');

    // The forum document sets `allowSignUp` to false, so the sign-up form
    // is unreachable. A control nobody can reach is a control that cannot
    // be tested.
    expect(source).not.toMatch(/SignUpModal/);
  });

  it('gates the settings-page button on the account\'s own flag', () => {
    const source = readSource('forum.js');

    expect(source).toMatch(/this\.user\.canEditNickname\(\)/);
  });

  it('saves through the account\'s own update', () => {
    const source = readSource('components/NicknameModal.js');

    // Upstream's nickname is an ATTRIBUTE of the user resource: there is
    // no route of its own.
    expect(source).toMatch(/\.save\(\s*\{ nickname: this\.nickname\(\) \}/);
  });

  it('does not save an unchanged nickname', () => {
    const source = readSource('components/NicknameModal.js');

    // Upstream's modal hides itself when the name is unchanged, and a
    // PATCH that changes nothing is a request the server has no reason
    // to accept.
    expect(source).toMatch(/this\.nickname\(\) === app\.session\.user\.displayName\(\)/);
  });

  it('the admin page warns when the driver is wrong', () => {
    const source = readSource('admin.js');

    // Upstream's `customSetting` warning: with the driver off, every
    // setting on the page configures nothing a reader can see.
    expect(source).toMatch(/display_name_driver === 'nickname'/);
    expect(source).toMatch(/Basics Page/);
  });

  it('the admin bundle uses plain labels, not trans()', () => {
    const source = readSource('admin.js');

    // The shell loads an extension's catalogue for the FORUM app only, and
    // the core's `admin-en.js` carries only `core.*` — so a `trans()` call
    // here renders its raw key. That is why the tags and sitemap extensions
    // have no `trans()` in their admin bundles either.
    expect(source).not.toMatch(/trans\(\s*'flarum-nicknames\.admin/);
  });

  it('labels the driver on the Basics page', () => {
    const source = readSource('admin.js');

    // The Basics page lists a driver for every identifier the server
    // publishes and labels each from its own `driverLocale()` table,
    // falling back to the raw identifier — so without this the operator's
    // new option reads lower-case `nickname`.
    expect(source).toMatch(/extendMethod\(BasicsPage, 'driverLocale'/);
    expect(source).toMatch(/display_name\.nickname = 'Nickname'/);
  });

  it('the admin page registers the permission', () => {
    const source = readSource('admin.js');

    // Upstream's key, so the admin grid writes the name the server
    // reads.
    expect(source).toMatch(/permission: 'user\.editOwnNickname'/);
  });
});
