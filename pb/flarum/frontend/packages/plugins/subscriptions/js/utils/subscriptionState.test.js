import { SUBSCRIPTION_STATES, nextSubscription, subscriptionState } from './subscriptionState';

// The subscription's three states.
//
// The state is the READER's own, so it is a pure function of what the
// reader chose — and the button's save is what the server's setter
// accepts.
//
// **AN UNRECOGNISED VALUE IS THE `none` STATE.** Upstream's setter
// checks `if (! in_array($subscription, ['follow', 'ignore']))` and
// falls back to null, so the frontend must agree: a value the server
// would clear is a value the button must not offer.

describe('the subscription state', () => {
  it('knows the three states', () => {
    expect(Object.keys(SUBSCRIPTION_STATES).sort()).toEqual(['follow', 'ignore', 'none']);
  });

  it('reads a discussion with no subscription as the none state', () => {
    expect(subscriptionState(null)).toBe('none');
    expect(subscriptionState(undefined)).toBe('none');
    expect(subscriptionState('')).toBe('none');
  });

  it('reads the two real subscriptions as themselves', () => {
    expect(subscriptionState('follow')).toBe('follow');
    expect(subscriptionState('ignore')).toBe('ignore');
  });

  it('treats an unrecognised value as the none state', () => {
    // A value the server would CLEAR must not be drawn as a state of
    // its own — or the button would offer to re-subscribe to a
    // subscription the server never stored.
    expect(subscriptionState('bogus')).toBe('none');
    expect(subscriptionState('following')).toBe('none');
  });

  it('saves follow from the none state', () => {
    expect(nextSubscription(null)).toBe('follow');
    expect(nextSubscription('none')).toBe('follow');
  });

  it('saves nothing from the two states a reader can leave', () => {
    // `null` is how a reader unfollows: upstream's setter falls back to
    // null for a value it does not accept, and the null clears the
    // subscription.
    expect(nextSubscription('follow')).toBeNull();
    expect(nextSubscription('ignore')).toBeNull();
  });

  it('saves nothing from an unrecognised value too', () => {
    expect(nextSubscription('bogus')).toBe('follow');
  });
});
