// The Mentions extension's forum initialiser.
//
// The server already does the work: a post that says `@alice` stores
// the mention, notifies Alice, and the post resource carries
// `mentionedByCount` and the `mentionedBy` relationship.
//
// What the front end adds is the NOTIFICATION COMPONENT. The SPA looks
// a notification's component up by its `contentType`
// (`NotificationType.tsx` reads `notification.contentType()` and uses
// it as the key into `app.notificationComponents`), so a kind with no
// registered component renders an EMPTY ROW — the unread badge still
// counts it, because the badge reads `isRead`.
//
// The server sends the kind as `contentType`, so registering the
// component under that name is what makes the row appear.
//
// NOTHING may touch `app.forum` or `app.session` at module scope: the
// shell runs `app.load(payload)`, then `app.bootExtensions(...)`, and
// only then `app.boot()` — and `app.boot()` is what assigns them.
// `app.request` reads `this.session.csrfToken`, so a request fired
// from an extender would throw on an undefined session.
//
// The extender only registers a component and a model method, and the
// requests happen later, on a click — long after the app is booted.
import app from 'flarum/forum/app';
import Extend from 'flarum/common/extenders';
import { extend as extendMethod } from 'flarum/common/extend';
import Notification from 'flarum/forum/components/Notification';
import NotificationModel from 'flarum/common/models/Notification';
import Post from 'flarum/common/models/Post';

/**
 * The `UserMentionedNotification` component displays a notification
 * which indicates that the reader was mentioned in a post.
 */
class UserMentionedNotification extends Notification {
  icon() {
    return 'fas fa-at';
  }

  href() {
    const notification = this.attrs.notification;
    const post = notification.post();

    if (!post) {
      return '#';
    }

    return app.route.post(post);
  }

  content() {
    // **THE KEY IS THE PLUGIN'S OWN, `flarum-mentions.…`.** The component
    // asks for `core.forum.notifications.mentioned_text`, which no catalogue
    // carries — the core's `core.forum.notifications` block has no such key,
    // and the extension's own catalogue spells these `flarum-mentions.…` —
    // so the notification's text rendered as the raw key. The extension's
    // catalogue is what carries the wording, and it is loaded from the
    // extension's own `Locale` bundle.
    const user = this.attrs.notification.fromUser();

    // No user means no name to put in the sentence, and `fromUser()` can be
    // null (the account was deleted, or the row was seeded without one).
    // The likes plugin guards the same way.
    if (!user) return null;

    // The USER MODEL, not the handle: the translator turns a `user`
    // parameter into the catalogue's `{username}` and fills it with
    // `displayName()`. `user.username()` would render the login handle.
    return app.translator.trans('flarum-mentions.forum.notifications.user_mentioned_text', { user });
  }

  excerpt() {
    // Upstream's mention notification carries no excerpt text, and neither
    // does this extension's catalogue, so there is nothing to show here. The
    // earlier implementation asked for a `core.forum.notifications.mentioned_excerpt`
    // key that no catalogue carried, so the excerpt rendered as the raw key
    // (the notification's excerpt is only rendered when it is non-empty, so
    // the defect only showed on the rows that had one).
    return null;
  }
}

export const extend = [
  // The notification's `post` relationship.
  //
  // The server sends it, and the notification component links to the
  // post — but the core's Notification model declares no accessor for
  // it, so `notification.post()` does not exist without this.
  //
  // It has to be registered as a MODEL METHOD: the server sends it as
  // a relationship, and `notification.post()` is a method call.
  new Extend.Model(NotificationModel).hasOne('post'),

  // The post's own mention attributes.
  //
  // The same reason: the server sends them as plain attributes, and
  // `post.mentionedByCount()` is a method call — without the
  // registration the method does not exist on the model and the render
  // throws.
  new Extend.Model(Post).hasMany('mentionedBy').attribute('mentionedByCount'),

  // The notification component for the mention kind.
  //
  // The name is the kind the SERVER sends: the notifications
  // collection's `type` field carries `userMentioned` (upstream's
  // `UserMentionedBlueprint::getType()`), and the serializer publishes
  // it as `contentType`.
  new Extend.Notification().add('userMentioned', UserMentionedNotification),

  {
    extend() {
      // The row on the settings page's notification grid.
      //
      // Without it a mention arrives and the reader has no control over it —
      // and no way to learn it exists. The key the grid writes is
      // `notify_userMentioned_alert`, which the server publishes in the
      // user's `preferences` and honours when it writes the notification, so
      // the checkbox and the write path agree.
      //
      // The component is named by PATH, not imported: `NotificationGrid`
      // lives in a lazy chunk, so a static import would resolve to
      // `undefined` at bundle-evaluation time and the `extend` call would
      // throw. Naming the path defers the registration through
      // `flarum.reg.onLoad` until the chunk lands — which is what upstream's
      // own `extend('flarum/forum/components/NotificationGrid', ...)` does.
      //
      // The label is untranslated English: this port ships no locale bundle
      // for the extension, and a missing key renders literally.
      extendMethod('flarum/forum/components/NotificationGrid', 'notificationTypes', function (items) {
        items.add('userMentioned', {
          name: 'userMentioned',
          icon: 'fas fa-at',
          label: 'Notify me when someone mentions me',
        });
      });
    },
  },
];
