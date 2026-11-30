import app from '../../forum/app';
import m from 'mithril';
import PaginatedListState from '../../common/states/PaginatedListState';
import Notification from '../../common/models/Notification';

export default class NotificationListState extends PaginatedListState<Notification> {
  constructor() {
    super({}, 1, null);
  }

  get type(): string {
    return 'notifications';
  }

  /**
   * Load the next page of notification results.
   */
  load(): Promise<void> {
    if (app.session.user?.newNotificationCount()) {
      this.pages = [];
      this.location = { page: 1 };
    }

    if (this.pages.length > 0) {
      return Promise.resolve();
    }

    app.session.user?.pushAttributes({ newNotificationCount: 0 });

    return super.loadNext();
  }

  /**
   * Add a notification that arrived over the realtime channel to the FRONT
   * of the list.
   *
   * The list is rendered from this state's OWN pages, not from the store —
   * `NotificationList` maps `state.getPages()`. So pushing the resource into
   * the store is not enough on its own: the store is where the RELATIONSHIPS
   * are resolved (the `fromUser`, the discussion), and the list is where the
   * ROWS come from. Both are needed, and this is the second half.
   *
   * The notification goes to the FRONT because the list is newest-first, and
   * a notification that arrived over the socket is the newest one there is.
   * `PaginatedListState.push` appends to the LAST page — which is where a
   * model that was just loaded belongs, not one that was just created.
   */
  prepend(notification: Notification): void {
    const pages = this.getPages();

    // The list has not been loaded yet: there is nothing to prepend to,
    // and the next load will fetch the notification anyway.
    if (pages.length === 0) return;

    pages[0].items.unshift(notification);

    m.redraw();
  }

  /**
   * Mark all of the notifications as read.
   */
  markAllAsRead() {
    if (this.pages.length === 0) return;

    app.session.user?.pushAttributes({ unreadNotificationCount: 0 });

    this.pages.forEach((page) => {
      page.items.forEach((notification) => notification.pushAttributes({ isRead: true }));
    });

    return app.request({
      url: app.forum.attribute('apiUrl') + '/notifications/read',
      method: 'POST',
    });
  }

  /**
   * Delete all of the notifications for this user.
   */
  deleteAll() {
    if (this.pages.length === 0) return;

    app.session.user?.pushAttributes({ unreadNotificationCount: 0 });

    this.pages = [];

    return app.request({
      url: app.forum.attribute('apiUrl') + '/notifications',
      method: 'DELETE',
    });
  }
}
