// The subscription's three states, and what each of them saves.
//
// The state is the READER's own, so it is a pure function of what the
// reader chose — and the three states are what upstream's extension
// offers (`follow`, `ignore` and nothing).
//
// **THE SAVE IS THE SERVER'S OWN ANSWER.** Upstream's setter checks
// `if (! in_array($subscription, ['follow', 'ignore']))` and falls back
// to null, so an unrecognised value CLEARS the subscription. The button
// therefore sends `null` to leave a subscription, and the server's rule
// is what makes that work — the frontend does not need a third state for
// "unsubscribed", because "no subscription" IS the empty value.

/** The subscription states, and what each saves. */
export const SUBSCRIPTION_STATES = {
  none: {
    /** The label the follow button carries. */
    labelKey: 'flarum-subscriptions.forum.discussion_controls.follow_button',
    /** The value the button saves. */
    save: 'follow',
  },
  follow: {
    labelKey: 'flarum-subscriptions.forum.discussion_controls.unfollow_button',
    save: null,
  },
  ignore: {
    labelKey: 'flarum-subscriptions.forum.discussion_controls.unignore_button',
    save: null,
  },
};

/**
 * The state a discussion is in for the reader.
 *
 * A discussion with NO subscription is in the `none` state — which is
 * what upstream's nullable attribute means, and what the frontend
 * branches on (`discussion.subscription() || 'none'`).
 */
export function subscriptionState(subscription) {
  if (subscription === 'follow' || subscription === 'ignore') {
    return subscription;
  }

  return 'none';
}

/**
 * What the control button saves for a discussion in a given state.
 *
 * It answers `null` for the two states a reader can LEAVE, and `follow`
 * for the state a reader can ENTER — so a reader who ignores a
 * discussion un-ignores it, and one who follows it unfollows it.
 */
export function nextSubscription(subscription) {
  const state = SUBSCRIPTION_STATES[subscriptionState(subscription)];

  return state.save;
}
