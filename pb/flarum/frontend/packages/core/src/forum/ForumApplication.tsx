import app from './app';

import History from './utils/History';
import Pane from './utils/Pane';
import DiscussionPage from './components/DiscussionPage';
import HeaderPrimary from './components/HeaderPrimary';
import HeaderSecondary from './components/HeaderSecondary';
import DiscussionRenamedNotification from './components/DiscussionRenamedNotification';
import CommentPost from './components/CommentPost';
import DiscussionRenamedPost from './components/DiscussionRenamedPost';
import routes, { ForumRoutes, makeRouteHelpers } from './routes';
import Application, { ApplicationData } from '../common/Application';
import Button from '../common/components/Button';
import Navigation from '../common/components/Navigation';
import NotificationListState from './states/NotificationListState';
import GlobalSearchState from './states/GlobalSearchState';
import DiscussionListState from './states/DiscussionListState';
import ComposerState from './states/ComposerState';
import isSafariMobile from './utils/isSafariMobile';
import registerServiceWorker from './utils/registerServiceWorker';
import isOpenedAsApp from './utils/isOpenedAsApp';
import routeInternalLinks from './utils/routeInternalLinks';

import type Notification from './components/Notification';
import type Post from './components/Post';
import type Discussion from '../common/models/Discussion';
import type NotificationModel from '../common/models/Notification';
import type PostModel from '../common/models/Post';
import extractText from '../common/utils/extractText';
import drainPrefetchQueue from '../common/utils/drainPrefetchQueue';
import Notices from './components/Notices';
import Footer from './components/Footer';
import SearchManager from '../common/SearchManager';
import homepageAddress from './utils/homepageAddress';
import RealtimeClient, { realtimeUrl, userChannel } from './utils/realtimeClient';

export interface ForumApplicationData extends ApplicationData {}

export default class ForumApplication extends Application {
  /**
   * A map of notification types to their components.
   */
  notificationComponents: Record<string, ComponentClass<{ notification: NotificationModel }, Notification<{ notification: NotificationModel }>>> = {
    discussionRenamed: DiscussionRenamedNotification,
  };

  /**
   * A map of post types to their components.
   */
  postComponents: Record<string, ComponentClass<{ post: PostModel }, Post<{ post: PostModel }>>> = {
    comment: CommentPost,
    discussionRenamed: DiscussionRenamedPost,
  };

  /**
   * An object which controls the state of the page's side pane.
   */
  pane: Pane | null = null;

  /**
   * The app's history stack, which keeps track of which routes the user visits
   * so that they can easily navigate back to the previous route.
   */
  history: History = new History();

  /**
   * An object which controls the state of the user's notifications.
   */
  notifications: NotificationListState = new NotificationListState();

  /**
   * An object which stores the global search state and manages search capabilities.
   */
  search: SearchManager<GlobalSearchState> = new SearchManager(new GlobalSearchState());

  /**
   * An object which controls the state of the composer.
   */
  composer: ComposerState = new ComposerState();

  /**
   * An object which controls the state of the cached discussion list, which
   * is used in the index page and the slideout pane.
   */
  discussions: DiscussionListState = new DiscussionListState({});

  route: typeof Application.prototype.route & ForumRoutes;

  data!: ForumApplicationData;

  /**
   * The realtime client, created on first use.
   *
   * It is lazy because the URL depends on the forum's mount path, which is
   * only known once the boot payload has been read; a field initialiser would
   * run before that.
   */
  protected realtimeClient: RealtimeClient | null = null;

  /**
   * The forum's live connection.
   *
   * A page subscribes to its channel and receives the events the server
   * publishes on it — there is no polling anywhere in the application.
   */
  get realtime(): RealtimeClient {
    if (!this.realtimeClient) {
      this.realtimeClient = new RealtimeClient({
        url: realtimeUrl(this.forum.attribute<string>('basePath') || ''),
      });
    }

    return this.realtimeClient;
  }

  /** Drops the notification-badge subscription. */
  protected unregisterNotifications: (() => void) | null = null;

  /**
   * Subscribes the signed-in account's badge to its own channel.
   *
   * A guest has no channel and no badge, so there is nothing to subscribe to.
   */
  protected subscribeToNotifications(): void {
    const user = this.session.user;
    const id = user?.id();
    if (!user || !id) return;

    this.unregisterNotifications?.();
    this.unregisterNotifications = this.realtime.subscribe(userChannel(id), (event) => {
      if (event.type !== 'notification.created') return;

      // The notification is PUSHED INTO THE STORE, so the inbox renders it
      // without a refetch.
      //
      // Upstream's `flarum/realtime` publishes the notification as a JSON:API
      // document and the client answers with `app.store.pushPayload(data)`:
      // the resource lands in the store, and the inbox list — which reads
      // the store — shows it at once.
      //
      // This port published a summary (`{id, kind, user}`), which
      // `pushPayload` cannot consume: it wants a document with `data`, and
      // the records the relationships point at under `included`. So the only
      // thing the client could do was bump the badge counter, and the inbox
      // stayed stale until the reader reloaded the page.
      //
      // The payload is the RESOURCE, so it is pushed with the same call the
      // API response would use. A payload that is not a document (an older
      // server, or the summary fallback) is ignored rather than pushed: a
      // half-resource in the store is a row that renders blank.
      const payload = event.data as any;
      if (payload && payload.data && payload.data.type) {
        try {
          const model = this.store.pushPayload(payload);

          // The store is where the RELATIONSHIPS are resolved; the LIST is
          // where the ROWS come from. `NotificationList` maps
          // `state.getPages()`, so a notification that is only in the store
          // is not shown — the list has to be told about it as well.
          if (model) {
            this.notifications.prepend(model as any);
          }
        } catch {
          // A store that rejects the resource leaves the badge bumped and
          // the inbox stale — which is where this port already was, so a
          // failure here is not worse than the old behaviour.
        }
      }

      user.pushAttributes({ newNotificationCount: (user.newNotificationCount() ?? 0) + 1 });
      m.redraw();
    });
  }

  constructor() {
    super();

    routes(this);

    this.route = Object.assign((Object.getPrototypeOf(Object.getPrototypeOf(this)) as Application).route.bind(this), makeRouteHelpers(this));
  }

  /**
   * @inheritdoc
   */
  mount() {
    // Get the configured default route and update that route's path to be '/'.
    // Push the homepage as the first route, so that the user will always be
    // able to click on the 'back' button to go home, regardless of which page
    // they started on.
    const defaultRoute = this.forum.attribute<string>('defaultRoute');
    let defaultAction = 'index';

    for (const i in this.routes) {
      if (this.routes[i].path === defaultRoute) defaultAction = i;
    }

    this.routes[defaultAction].path = '/';
    this.history.push(defaultAction, extractText(this.translator.trans('core.forum.header.back_to_index_tooltip')), '/');

    this.pane = new Pane(document.getElementById('app'));

    m.route.prefix = '';

    const homepage = homepageAddress(window.location, this.forum.attribute('basePath'), defaultRoute);
    if (homepage) window.history.replaceState(window.history.state, '', homepage);

    super.mount(this.forum.attribute('basePath'));

    // The notification badge is PUSHED, not polled: the server publishes
    // `notification.created` on the signed-in account's own channel, so the
    // badge count is incremented the moment the inbox row exists. Polling the
    // user record was never an option — `newNotificationCount` is a
    // client-side counter that opening the list zeroes, so a refetch would
    // resurrect a badge the reader had already cleared.
    this.subscribeToNotifications();

    // We mount navigation and header components after the page, so components
    // like the back button can access the updated state when rendering.
    m.mount(document.getElementById('app-navigation')!, {
      view: () => <Navigation className="App-backControl" drawer />,
    });
    m.mount(document.getElementById('header-navigation')!, Navigation);
    m.mount(document.getElementById('header-primary')!, HeaderPrimary);
    m.mount(document.getElementById('header-secondary')!, HeaderSecondary);
    m.mount(document.getElementById('notices')!, Notices);
    m.mount(document.getElementById('footer')!, Footer);

    // Registered before the listeners below, which are bound to elements that
    // are not on every page — so a missing one cannot stop this from running.
    routeInternalLinks();

    // Route the home link back home when clicked. We do not want it to register
    // if the user is opening it in a new tab, however.
    document.getElementById('home-link')?.addEventListener('click', (e) => {
      if (e.ctrlKey || e.metaKey || e.button === 1) return;
      e.preventDefault();
      app.history.home();

      // Reload the current user so that their unread notification count is refreshed.
      // If that fails, the request has shown its own error.
      const userId = app.session.user?.id();
      if (userId) {
        app.store.find('users', userId).catch(() => {});
        m.redraw();
      }
    });

    if (isSafariMobile()) {
      $(() => {
        $('.App').addClass('mobile-safari');
      });
    }

    registerServiceWorker(this.forum.attribute('basePath'), this.forum.attribute<boolean>('serviceWorker'));

    if (isOpenedAsApp()) {
      import('./utils/pullToRefresh')
        .then(({ default: pullToRefresh }) => pullToRefresh())
        .catch((error) => console.error('Could not load pull-to-refresh:', error));
    }

    // Once the app is mounted, warm any registered code-split chunks in the
    // background so later navigations don't pay for them on the critical path.
    drainPrefetchQueue(this.prefetch);
  }

  /**
   * Check whether or not the user is currently viewing a discussion.
   */
  public viewingDiscussion(discussion: Discussion): boolean {
    return this.current.matches(DiscussionPage, { discussion });
  }

  /**
   * Whether we have already alerted the user that the forum's assets have been
   * updated since they loaded the page. Ensures the prompt is shown only once.
   */
  private assetsRevisionAlertShown = false;

  /**
   * When the server reports an asset revision (on an API response) that differs
   * from the one this page booted with, the forum's JS/CSS has been rebuilt since
   * load. Prompt the user to reload to pick up the new assets, at most once.
   *
   * Both values are produced server-side (see `AssetsRevision`), so they are
   * directly comparable regardless of which versioner the forum uses.
   *
   * Public so the realtime extension can call it with a pushed revision token.
   */
  public checkAssetsRevision(serverRevision: string | null): void {
    const bootedRevision = this.data?.assetsRevision;

    if (!serverRevision || !bootedRevision || serverRevision === bootedRevision || this.assetsRevisionAlertShown) {
      return;
    }

    this.assetsRevisionAlertShown = true;

    this.alerts.show(
      {
        type: 'warning',
        dismissible: true,
        controls: [
          <Button className="Button Button--link" onclick={() => window.location.reload()}>
            {app.translator.trans('core.lib.assets_updated.reload_button')}
          </Button>,
        ],
      },
      app.translator.trans('core.lib.assets_updated.message')
    );
  }
}
