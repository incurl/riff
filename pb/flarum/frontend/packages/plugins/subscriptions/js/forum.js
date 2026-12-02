// The Subscriptions extension's forum initialiser.
//
// Upstream's `flarum/subscriptions` has NO route: the subscription is a
// WRITABLE ATTRIBUTE on the discussion resource, and the frontend writes
// it with `discussion.save({ subscription: 'follow' })`.
//
// The server does the work: the PATCH stores the reader's own state, the
// discussion resource carries `subscription` back, and a reply notifies
// the discussion's followers.
//
// What the front end adds is the READ SIDE — the badge, the controls and
// the sidebar menu — and the model accessors they read.
//
// **THE MODEL ACCESSORS ARE NOT OPTIONAL.** The server sends
// `subscription` and `lastReadPostNumber` as plain attributes, and the
// core's `Discussion` model declares neither — so `discussion.subscription()`
// does not exist without `new Extend.Model(Discussion).attribute(…)`, and
// a read of it throws inside the render.
//
// NOTHING may touch `app.forum` or `app.session` at module scope: the
// shell runs `app.load(payload)`, then `app.bootExtensions(…)`, and only
// then `app.boot()` — and `app.boot()` is what assigns them.
import app from 'flarum/forum/app';
import Extend from 'flarum/common/extenders';
import { extend as extendMethod } from 'flarum/common/extend';
import Discussion from 'flarum/common/models/Discussion';
import Badge from 'flarum/common/components/Badge';
import Icon from 'flarum/common/components/Icon';
import Button from 'flarum/common/components/Button';
import DiscussionControls from 'flarum/forum/utils/DiscussionControls';
import Notification from 'flarum/forum/components/Notification';

import { SUBSCRIPTION_STATES, nextSubscription, subscriptionState } from './utils/subscriptionState';

/**
 * The `NewPostNotification` component displays a notification that
 * someone posted in a discussion the reader follows.
 *
 * The name is the kind the SERVER sends: the notifications collection's
 * `type` field carries `newPost` (upstream's
 * `NewPostBlueprint::getType()`), and the serializer publishes it as
 * `contentType`. The SPA looks the component up by that name, so a kind
 * with no registered component renders an EMPTY ROW — the unread badge
 * still counts it, because the badge reads `isRead`.
 */
class NewPostNotification extends Notification {
  icon() {
    return 'fas fa-star';
  }

  href() {
    const notification = this.attrs.notification;
    const discussion = notification.subject();

    if (!discussion) {
      return '#';
    }

    return app.route.discussion(discussion);
  }

  content() {
    // **THE KEY IS THE EXTENSION'S OWN, `flarum-subscriptions.…`.** The
    // shell adds the core catalogue plus the ACTIVE locale's, and
    // neither carries the extension's namespace — so a key from another
    // namespace renders as the raw key.
    const user = this.attrs.notification.fromUser();

    if (!user) {
      return null;
    }

    // **THE PARAMETER IS THE USER MODEL, NOT A STRING.** Flarum's translator
    // has a `preprocessParameters` step: a `user` parameter is turned into the
    // `{username}` the catalogue asks for, and it is filled with
    // `username(user)`, which is `user.displayName()`. Passing
    // `user.username()` instead renders the LOGIN HANDLE — a reader whose
    // display name is "Ada Lovelace" appeared as "adal".
    return app.translator.trans('flarum-subscriptions.forum.notifications.new_post_text', { user });
  }

  excerpt() {
    // Upstream's notification carries no excerpt text, and neither does
    // this extension's catalogue.
    return null;
  }
}

export const extend = [
  // The discussion's own subscription and read position.
  //
  // The server sends them as plain attributes, and `discussion.subscription()`
  // is a METHOD call — without the registration the method does not exist
  // on the model and the render throws.
  new Extend.Model(Discussion).attribute('subscription').attribute('lastReadPostNumber'),

  // The notification component for the reply kind.
  new Extend.Notification().add('newPost', NewPostNotification),

  {
    extend() {
      // The star badge on a discussion the reader follows or ignores.
      //
      // The badge is drawn from the READER's own subscription, so the
      // list of a signed-out reader carries no badge — which is right:
      // the state is the reader's own and there is none.
      extendMethod(Discussion.prototype, 'badges', function (badges) {
        let badge;

        switch (this.subscription()) {
          case 'follow':
            badge = (
              <Badge
                label={app.translator.trans('flarum-subscriptions.forum.badge.following_tooltip')}
                icon="fas fa-star"
                type="following"
                tabindex="0"
              />
            );
            break;

          case 'ignore':
            badge = (
              <Badge
                label={app.translator.trans('flarum-subscriptions.forum.badge.ignoring_tooltip')}
                icon="far fa-eye-slash"
                type="ignoring"
                tabindex="0"
              />
            );
            break;
        }

        if (badge) {
          badges.add('subscription', badge);
        }
      });

      // The row on the settings page's notification grid.
      //
      // **WITHOUT IT THE READER HAS NO CONTROL.** The notification is
      // written whenever the reader follows a discussion somebody replies
      // to, and the reader must be able to turn that off.
      //
      // The component is named by PATH, not imported: `NotificationGrid`
      // lives in a lazy chunk, so a static import would resolve to
      // `undefined` at bundle-evaluation time and the `extend` call would
      // throw. Naming the path defers the registration through
      // `flarum.reg.onLoad` until the chunk lands.
      //
      // The key the grid writes is `notify_newPost_alert`, which the
      // server publishes in the user's `preferences` and honours when it
      // writes the notification, so the checkbox and the write path
      // agree.
      extendMethod('flarum/forum/components/NotificationGrid', 'notificationTypes', function (items) {
        items.add('newPost', {
          name: 'newPost',
          icon: 'fas fa-star',
          label: app.translator.trans('flarum-subscriptions.forum.settings.notify_new_post_label'),
        });
      });

      // The follow button in a discussion list's controls.
      //
      // **THE BUTTON IS THE SERVER'S OWN ANSWER.** The three states are
      // the subscription's, and the save sends the NEXT one: `follow`,
      // `null` (unfollow) or `null` (unignore). The server clears an
      // unrecognised value, so `null` is how a reader leaves a
      // subscription.
      extendMethod(DiscussionControls, 'userControls', function (items, discussion, context) {
        if (!app.session.user) {
          return;
        }

        // The icons differ per state, the labels and the saved value come
        // from the tested module.
        const icons = {
          none: <Icon name="fa-solid fa-star" className="Button-icon" noStyleOverride />,
          follow: <Icon name="fa-regular fa-star" className="Button-icon" noStyleOverride />,
          ignore: 'fas fa-eye',
        };

        const subscription = subscriptionState(discussion.subscription());

        items.add(
          'subscription',
          <Button
            icon={icons[subscription]}
            onclick={discussion.save.bind(discussion, { subscription: nextSubscription(subscription) })}
          >
            {app.translator.trans(SUBSCRIPTION_STATES[subscription].labelKey)}
          </Button>
        );
      });
    },
  },
];
