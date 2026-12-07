// The Points Ledger extension's pure module.
//
// These are the decisions that are cheap to get wrong and expensive to
// notice: a balance rendered without a sign, a button enabled for a
// privilege the member cannot afford, a progress bar wider than its
// container. None of them throws, so a browser test would pass while the
// page said something false.
import {
  actionLabel,
  canAfford,
  formatEntryAmount,
  formatPoints,
  newIdempotencyKey,
  privilegeLabel,
  progressPercent,
  signedAmount,
} from './points';

describe('points', () => {
  it('groups a balance in threes without following the browser locale', () => {
    expect(formatPoints(0)).toBe('0');
    expect(formatPoints(100)).toBe('100');
    expect(formatPoints(1000)).toBe('1,000');
    expect(formatPoints(1234567)).toBe('1,234,567');

    // The one that matters: `toLocaleString` would render this as
    // `12.345` on a German machine and `12,345` on an English one, so two
    // members of one forum would read the same balance differently.
    expect(formatPoints(12345)).toBe('12,345');
  });

  it('keeps a negative amount negative', () => {
    expect(formatPoints(-5)).toBe('-5');
    expect(formatPoints(-1234)).toBe('-1,234');
  });

  it('truncates a fractional amount rather than rounding it', () => {
    // Points are integers on the server, so a fractional value is a bug
    // somewhere else; truncating keeps the display honest instead of
    // inventing a round number.
    expect(formatPoints(10.9)).toBe('10');
  });

  it('derives the sign from the direction, not from the amount', () => {
    // The server always sends a POSITIVE amount plus a direction, so a
    // credit is positive and a debit is negative — the amount alone never
    // says which.
    expect(signedAmount({ amount: 10, direction: 'credit' })).toBe(10);
    expect(signedAmount({ amount: 10, direction: 'debit' })).toBe(-10);

    expect(formatEntryAmount({ amount: 30, direction: 'credit' })).toBe('+30');
    expect(formatEntryAmount({ amount: 1234, direction: 'debit' })).toBe('−1,234');
  });

  it('renders an unknown action type readably rather than blank', () => {
    expect(actionLabel('create_post')).toBe('Create post');
    expect(actionLabel('daily_sign_in')).toBe('Daily sign in');

    // A type this build has never heard of still says something.
    expect(actionLabel('future_action_here')).toBe('Future action here');
    expect(actionLabel('')).toBe('');
  });

  it('falls back to the identifier when a label is unknown', () => {
    // An unknown privilege is still named: a blank cell is worse than the
    // raw identifier, because the reader cannot tell what they are buying.
    expect(privilegeLabel('pin_discussion')).toBe('Pin discussion');
    expect(privilegeLabel('mystery_privilege')).toBe('Mystery privilege');
  });

  it('refuses a privilege the member cannot afford', () => {
    expect(canAfford(500, 500)).toBe(true);
    expect(canAfford(499, 500)).toBe(false);
    expect(canAfford(1000, 500)).toBe(true);
  });

  it('never offers a disabled or free privilege', () => {
    // A zero cost is how an operator takes a privilege out of the shop,
    // so it must not read as "free".
    expect(canAfford(1000, 0)).toBe(false);
    expect(canAfford(1000, 500, false)).toBe(false);
  });

  it('clamps progress to a bar that fits its container', () => {
    expect(progressPercent(0)).toBe(0);
    expect(progressPercent(0.5)).toBe(50);
    expect(progressPercent(1)).toBe(100);

    // A value outside the range is the shape a broken answer takes, and an
    // unclamped one silently draws a bar wider than the page.
    expect(progressPercent(2)).toBe(100);
    expect(progressPercent(-1)).toBe(0);
    expect(progressPercent(undefined)).toBe(0);
  });

  it('mints a distinct idempotency key per attempt', () => {
    const first = newIdempotencyKey('redeem');
    const second = newIdempotencyKey('redeem');

    expect(first).not.toBe(second);
    expect(first.startsWith('redeem:')).toBe(true);
  });
});
