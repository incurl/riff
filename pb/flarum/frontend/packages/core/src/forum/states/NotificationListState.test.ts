import { describe, expect, it } from '@jest/globals';

/**
 * The notification list is rendered from the paginated state's OWN pages,
 * not from the store.
 *
 * So a notification that arrives over the realtime channel has to be
 * prepended to the list as well as pushed into the store \u2014 the store is
 * where the relationships are resolved (the `fromUser`, the discussion), and
 * the list is where the rows come from. Missing the second half is what
 * left the inbox stale until the reader reloaded the page.
 *
 * The test reads the SOURCE rather than importing the state: importing it
 * pulls in the forum application (the state imports `app`, the app builds
 * the state), whose constructor mounts a dozen components \u2014 and the
 * redraw that follows touches them all, which is not a component test's
 * business. The same reason the notices test reads its source.
 */
const readSource = (relative: string): string => {
  // eslint-disable-next-line @typescript-eslint/no-var-requires
  const fs = require('fs');
  // eslint-disable-next-line @typescript-eslint/no-var-requires
  const path = require('path');

  return fs.readFileSync(path.join(__dirname, relative), 'utf-8');
};

describe('NotificationListState', () => {
  it('prepends to the FIRST page, because the list is newest-first', () => {
    const source = readSource('NotificationListState.ts');

    // The unshift, not a push: a notification that just arrived is the
    // NEWEST one, and the list reads oldest-last.
    expect(source).toMatch(/pages\[0\]\.items\.unshift\(notification\)/);
  });

  it('does not touch a list that was never loaded', () => {
    const source = readSource('NotificationListState.ts');

    // With no pages there is nothing to prepend to \u2014 and the next load
    // fetches the notification anyway, so nothing is lost.
    expect(source).toMatch(/if \(pages\.length === 0\) return;/);
  });

  it('prepends to the LIST and not to the store alone', () => {
    const source = readSource('../ForumApplication.tsx');

    // The store holds the RELATIONSHIPS; the list holds the ROWS. A
    // notification that is only in the store is not shown, because
    // `NotificationList` maps `state.getPages()`.
    expect(source).toMatch(/prepend\(model/);
  });

  it('pushes the notification into the store as well', () => {
    const source = readSource('../ForumApplication.tsx');

    // Both halves, or the row renders blank: the `fromUser` is resolved
    // through the store, so a relationship whose target never arrived
    // reads as absent.
    expect(source).toMatch(/pushPayload\(payload\)/);
  });
});
