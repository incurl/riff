/**
 * The settings page's notification grid.
 *
 * The grid renders one row per notification KIND and one column per CHANNEL
 * (the web alert and the email), and every cell is a checkbox.
 *
 * The cell is DISABLED unless the reader's `preferences` map NAMES the key:
 *
 *     disabled={!(key in preferences)}
 *
 * which is upstream's rule — a kind nobody declared has no preference, so
 * there is nothing to toggle.
 *
 * The key is `notify_{kind}_{channel}`, so the grid's row and the server's
 * published preference have to agree. When they disagree the checkbox is
 * disabled and the reader cannot turn the notification on — a control that
 * changes nothing, and it looks like a broken page rather than a missing
 * kind.
 *
 * The test reads the SOURCE rather than mounting the grid: mounting pulls in
 * the forum application, whose constructor mounts a dozen components, and
 * the redraw that follows touches them all — which is not a component test's
 * business. The same reason the notices test reads its source.
 */
const readSource = (relative: string): string => {
  // eslint-disable-next-line @typescript-eslint/no-var-requires
  const fs = require('fs');
  // eslint-disable-next-line @typescript-eslint/no-var-requires
  const path = require('path');

  return fs.readFileSync(path.join(__dirname, relative), 'utf-8');
};

describe('the notification grid', () => {
  it('renders a checkbox per (kind, channel) pair', () => {
    const source = readSource('components/NotificationGrid.js');

    // The key the grid writes and the server reads.
    expect(source).toMatch(/'notify_' \+ type \+ '_' \+ method/);

    // A cell with no preference is disabled — upstream's rule, and the
    // reason a kind the server does not publish is a DEAD control.
    expect(source).toMatch(/disabled=\{!\(key in preferences\)\}/);
  });

  it('renders the two channels the forum delivers', () => {
    const source = readSource('components/NotificationGrid.js');

    expect(source).toMatch(/items\.add\('alert'/);
    expect(source).toMatch(/items\.add\('email'/);
  });

  it('has a row for every kind the forum sends', () => {
    // The core's own kind (a renamed discussion) is in upstream's grid,
    // because upstream's core sends that notification.
    const core = readSource('components/NotificationGrid.js');
    expect(core).toMatch(/items\.add\('discussionRenamed'/);

    // The plugin-owned kinds are added by the plugins, through the grid's
    // `notificationTypes` extender.
    const likes = readSource('../../../plugins/likes/js/forum.js');
    expect(likes).toMatch(/notificationTypes/);
    expect(likes).toMatch(/items\.add\('postLiked'/);

    const mentions = readSource('../../../plugins/mentions/js/forum.js');
    expect(mentions).toMatch(/notificationTypes/);
    expect(mentions).toMatch(/items\.add\('userMentioned'/);

    // The subscriptions extension's kind is upstream's `newPost` — the
    // name the SERVER sends, because the SPA looks the component up by
    // it.
    const subscriptions = readSource('../../../plugins/subscriptions/js/forum.js');
    expect(subscriptions).toMatch(/notificationTypes/);
    expect(subscriptions).toMatch(/items\.add\('newPost'/);
  });

  it('names the grid by PATH, because it lives in a lazy chunk', () => {
    // A static import of the grid resolves to `undefined` at bundle-
    // evaluation time, and the `extend` call throws on it — which `extend()`
    // swallows, so the row simply never appears.
    const likes = readSource('../../../plugins/likes/js/forum.js');
    expect(likes).toMatch(/extendMethod\('flarum\/forum\/components\/NotificationGrid', 'notificationTypes'/);

    const mentions = readSource('../../../plugins/mentions/js/forum.js');
    expect(mentions).toMatch(/extendMethod\('flarum\/forum\/components\/NotificationGrid', 'notificationTypes'/);

    const subscriptions = readSource('../../../plugins/subscriptions/js/forum.js');
    expect(subscriptions).toMatch(/extendMethod\('flarum\/forum\/components\/NotificationGrid', 'notificationTypes'/);
  });
});
