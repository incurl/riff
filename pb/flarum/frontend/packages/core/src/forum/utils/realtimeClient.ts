/**
 * The forum's realtime client.
 *
 * It speaks Centrifuge's JSON protocol over a plain WebSocket — the same
 * protocol the Go node is built on — and it is written here rather than pulled
 * from npm because the vendored frontend must not grow a dependency for one
 * file. The protocol is small: one JSON object per message, an `id` per command
 * and a reply carrying it, pushes carrying a channel and a payload.
 *
 * What it provides to the pages:
 *
 *   - `subscribe(channel, handler)` — a page gets the events of one channel and
 *     an unsubscribe function for `onremove`. Subscribing twice to the same
 *     channel is one subscribe request and two handlers.
 *   - `onPresence(channel, handler)` — who is looking at this discussion. It is
 *     driven by the `join`/`leave` pushes, so no presence command is sent.
 *   - RECOVERY: a channel remembers its stream position, and a reconnect
 *     resubscribes with that position, so a short network drop replays what was
 *     missed rather than forcing a page reload.
 *
 * The client reconnects with an exponential backoff, and immediately when the
 * tab becomes visible again — a reader returning to a backgrounded tab is
 * exactly who is looking at stale content.
 */

/** One pushed event: the forum's envelope, already unwrapped. */
export interface RealtimeEvent {
  type: string;
  data: Record<string, unknown>;
}

/** An account viewing a channel. */
export interface PresenceUser {
  /** The connection id, which is what join/leave identify. */
  client: string;
  /** The account id, empty for a guest. */
  user: string;
  username: string;
  avatar: string;
}

/** A channel event handler. */
export type RealtimeEventHandler = (event: RealtimeEvent) => void;

/** A presence handler, called with the channel's current viewers. */
export type PresenceHandler = (users: PresenceUser[]) => void;

/** Options for the client. */
export interface RealtimeOptions {
  /** The WebSocket URL, e.g. `wss://host/forum/realtime/websocket`. */
  url: string;
  /** The WebSocket constructor. A test seam; defaults to the global one. */
  WebSocketImpl?: typeof WebSocket;
  /** The reconnect delay calculator. A test seam. */
  backoff?: (attempt: number) => number;
}

/** One channel's state. */
interface ChannelState {
  handlers: Set<RealtimeEventHandler>;
  presenceHandlers: Set<PresenceHandler>;
  users: Map<string, PresenceUser>;
  epoch: string;
  offset: number;
  /** Whether the channel is currently subscribed on the live socket. */
  live: boolean;
}

/** The protocol's reply shape, only the fields this client reads. */
interface ProtocolReply {
  id?: number;
  error?: { code: number; message: string };
  connect?: Record<string, unknown>;
  subscribe?: {
    epoch?: string;
    offset?: number;
    publications?: Array<{ offset?: number; data?: unknown }>;
  };
}

/** The discussion-list channel: every change that reorders or adds a row. */
export const FORUM_CHANNEL = 'forum';

/** The channel for one discussion. */
export function discussionChannel(id: string): string {
  return `discussion:${id}`;
}

/** The channel for one account's private events. */
export function userChannel(id: string): string {
  return `user:${id}`;
}

/**
 * Builds the WebSocket URL from the forum's mount path.
 *
 * The scheme follows the page's: an https page gets wss, because a browser
 * refuses a plain WebSocket from a secure origin.
 */
export function realtimeUrl(basePath: string, location: Location = window.location): string {
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws';
  const path = basePath.endsWith('/') ? basePath.slice(0, -1) : basePath;
  return `${scheme}://${location.host}${path}/realtime/websocket`;
}

/** The default reconnect backoff: 1s, 2s, 4s … capped at 30s. */
export function defaultBackoff(attempt: number): number {
  return Math.min(30_000, 1_000 * 2 ** Math.max(0, attempt - 1));
}

export default class RealtimeClient {
  /** The WebSocket URL. */
  protected readonly url: string;
  /** The WebSocket constructor. */
  protected readonly WebSocketImpl: typeof WebSocket;
  /** The reconnect delay calculator. */
  protected readonly backoff: (attempt: number) => number;

  /** The live socket, or null. */
  protected socket: WebSocket | null = null;
  /** The next command id. */
  protected nextId = 1;
  /** Commands waiting for their reply, keyed by id. */
  protected pending = new Map<number, (reply: ProtocolReply) => void>();
  /** The channels the client wants, whether or not the socket is up. */
  protected channels = new Map<string, ChannelState>();
  /** The number of failed connection attempts since the last success. */
  protected attempts = 0;
  /** The pending reconnect timer. */
  protected reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  /** Whether the client was closed on purpose. */
  protected closed = false;
  /** Whether the socket completed its handshake. */
  protected connected = false;

  constructor(options: RealtimeOptions) {
    this.url = options.url;
    this.WebSocketImpl = options.WebSocketImpl ?? WebSocket;
    this.backoff = options.backoff ?? defaultBackoff;

    // A tab that comes back into view should catch up at once rather than
    // waiting out the backoff. The listener is bound once for the client's
    // lifetime; `close()` unregisters it.
    if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
      document.addEventListener('visibilitychange', this.onVisibilityChange);
      document.addEventListener('pageshow', this.onPageShow);
    }
  }

  /** Whether the socket is open and authenticated. */
  get isConnected(): boolean {
    return this.connected;
  }

  /**
   * Opens the connection.
   *
   * Calling it again while a socket exists is a no-op, so a page can call it
   * from `oncreate` without coordinating with the application's boot.
   */
  connect(): void {
    if (this.closed || (this.socket && this.connected)) return;

    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }

    let socket: WebSocket;
    try {
      socket = new this.WebSocketImpl(this.url);
    } catch {
      this.scheduleReconnect();
      return;
    }

    this.socket = socket;
    this.connected = false;

    socket.onopen = () => {
      // The handshake is a connect command. The credentials travel with the
      // HTTP upgrade (the session cookie) or in the URL, so the command itself
      // carries no token.
      this.command({ connect: {} }).catch(() => {
        // A refused handshake closes the socket; the close handler reconnects.
      });
      this.connected = true;
      this.attempts = 0;

      // Every channel is (re)subscribed after a connect: a new socket has no
      // subscriptions, and the remembered position is what makes the
      // resubscribe a recovery rather than a fresh start.
      for (const channel of this.channels.keys()) {
        this.sendSubscribe(channel);
      }
    };

    socket.onmessage = (event: MessageEvent) => {
      this.handleFrame(typeof event.data === 'string' ? event.data : '');
    };

    socket.onclose = () => {
      this.connected = false;
      this.socket = null;
      for (const state of this.channels.values()) state.live = false;
      this.scheduleReconnect();
    };

    socket.onerror = () => {
      // The close handler is the one that reconnects; an error is a symptom.
    };
  }

  /**
   * Subscribes to a channel and returns the unsubscribe function.
   *
   * The handler receives the forum's events only (`type` and `data`); the
   * transport's own join/leave pushes are reported through [onPresence].
   */
  subscribe(channel: string, handler: RealtimeEventHandler): () => void {
    const state = this.stateFor(channel);
    state.handlers.add(handler);

    this.connect();

    return () => {
      state.handlers.delete(handler);
      this.releaseIfUnused(channel, state);
    };
  }

  /**
   * Subscribes to a channel's presence and returns the unsubscribe function.
   *
   * The handler is called immediately with the current viewers, then on every
   * join and leave — so a component can render the list without waiting for
   * the first change.
   */
  onPresence(channel: string, handler: PresenceHandler): () => void {
    const state = this.stateFor(channel);
    state.presenceHandlers.add(handler);
    handler(this.viewers(channel));

    this.connect();

    return () => {
      state.presenceHandlers.delete(handler);
      this.releaseIfUnused(channel, state);
    };
  }

  /** The accounts currently viewing a channel. */
  viewers(channel: string): PresenceUser[] {
    const state = this.channels.get(channel);
    return state ? Array.from(state.users.values()) : [];
  }

  /** Closes the client and stops reconnecting. */
  close(): void {
    this.closed = true;

    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (typeof document !== 'undefined' && typeof document.removeEventListener === 'function') {
      document.removeEventListener('visibilitychange', this.onVisibilityChange);
      document.removeEventListener('pageshow', this.onPageShow);
    }

    const socket = this.socket;
    this.socket = null;
    this.connected = false;
    socket?.close();
  }

  /** Drops a channel once nothing is listening to it. */
  protected releaseIfUnused(channel: string, state: ChannelState): void {
    if (state.handlers.size > 0 || state.presenceHandlers.size > 0) return;

    this.channels.delete(channel);
    if (this.connected) this.sendUnsubscribe(channel);
  }

  /** Returns (creating on first use) a channel's state. */
  protected stateFor(channel: string): ChannelState {
    let state = this.channels.get(channel);
    if (!state) {
      state = {
        handlers: new Set(),
        presenceHandlers: new Set(),
        users: new Map(),
        epoch: '',
        offset: 0,
        live: false,
      };
      this.channels.set(channel, state);
    }
    return state;
  }

  /** Sends a subscribe command for a channel, once per live socket. */
  protected sendSubscribe(channel: string): void {
    const state = this.channels.get(channel);
    if (!state || state.live) return;

    state.live = true;

    const subscribe: Record<string, unknown> = {
      channel,
      // Presence and join/leave are what make "who is reading" work; the
      // recovery flag is what makes a reconnect resume instead of reload.
      join_leave: true,
      recover: true,
    };

    if (state.epoch) {
      subscribe.epoch = state.epoch;
      subscribe.offset = state.offset;
    }

    this.command({ subscribe })
      .then((reply) => {
        if (!reply.subscribe) return;

        // The recovered publications arrive with the reply, oldest first, and
        // must be dispatched before the live ones — anything the reader missed
        // while the socket was down.
        for (const publication of reply.subscribe.publications ?? []) {
          if (typeof publication.offset === 'number' && publication.offset > state.offset) {
            state.offset = publication.offset;
          }
          this.dispatchEvent(state, publication.data);
        }

        if (typeof reply.subscribe.epoch === 'string') state.epoch = reply.subscribe.epoch;
        if (typeof reply.subscribe.offset === 'number') state.offset = reply.subscribe.offset;
      })
      .catch(() => {
        // A refused subscription (a private channel, a signed-out reader) is
        // not retried here: the page's next mount asks again, and the answer
        // may legitimately change once the reader signs in.
        //
        // `unrecoverable position` arrives the same way, when the reconnect
        // comes back after the channel's one-minute history window. The page
        // keeps its (now stale) epoch/offset and stops receiving events until
        // it unmounts — a documented gap, see pb/flarum/realtime.md under
        // "Known gaps": clearing `epoch`/`offset` here would at least let
        // the next connect resubscribe from scratch.
        state.live = false;
      });
  }

  /** Sends an unsubscribe command. */
  protected sendUnsubscribe(channel: string): void {
    this.command({ unsubscribe: { channel } }).catch(() => {});
  }

  /** Sends one command and resolves with its reply. */
  protected command(payload: Record<string, unknown>): Promise<ProtocolReply> {
    const id = this.nextId++;
    const socket = this.socket;

    if (!socket) return Promise.reject(new Error('not connected'));

    return new Promise<ProtocolReply>((resolve, reject) => {
      this.pending.set(id, (reply) => {
        if (reply.error) {
          reject(new Error(reply.error.message));
          return;
        }
        resolve(reply);
      });

      try {
        socket.send(JSON.stringify({ ...payload, id }));
      } catch (error) {
        this.pending.delete(id);
        reject(error);
      }
    });
  }

  /** Routes one frame (which may hold several newline-delimited messages). */
  protected handleFrame(frame: string): void {
    for (const line of frame.split('\n')) {
      if (!line.trim()) continue;

      let message: ProtocolReply & { push?: any };
      try {
        message = JSON.parse(line);
      } catch {
        continue;
      }

      if (typeof message.id === 'number') {
        const settle = this.pending.get(message.id);
        if (settle) {
          this.pending.delete(message.id);
          settle(message);
        }
        continue;
      }

      // An empty object is the server's ping; the protocol's answer is an
      // empty object back, which is what keeps the connection alive.
      if (Object.keys(message).length === 0) {
        this.sendRaw('{}');
        continue;
      }

      const push = message.push;
      if (!push || typeof push.channel !== 'string') continue;

      const state = this.channels.get(push.channel);
      if (!state) continue;

      if (push.pub) {
        if (typeof push.pub.offset === 'number' && push.pub.offset > state.offset) {
          state.offset = push.pub.offset;
        }
        this.dispatchEvent(state, push.pub.data);
      }

      if (push.join?.info) {
        const user = presenceOf(push.join.info);
        if (user) {
          state.users.set(user.client, user);
          this.dispatchPresence(state);
        }
      }

      if (push.leave?.info) {
        const user = presenceOf(push.leave.info);
        if (user) {
          state.users.delete(user.client);
          this.dispatchPresence(state);
        }
      }
    }
  }

  /** Dispatches one publication to a channel's handlers. */
  protected dispatchEvent(state: ChannelState, data: unknown): void {
    if (!data || typeof data !== 'object') return;

    const envelope = data as { type?: unknown; data?: unknown };
    if (typeof envelope.type !== 'string') return;

    const event: RealtimeEvent = {
      type: envelope.type,
      data: (envelope.data as Record<string, unknown>) ?? {},
    };

    for (const handler of Array.from(state.handlers)) {
      try {
        handler(event);
      } catch {
        // One page's handler must not cost the others their event.
      }
    }
  }

  /** Dispatches a channel's presence to its presence handlers. */
  protected dispatchPresence(state: ChannelState): void {
    const users = Array.from(state.users.values());
    for (const handler of Array.from(state.presenceHandlers)) {
      try {
        handler(users);
      } catch {
        // As above.
      }
    }
  }

  /** Writes a raw frame. */
  protected sendRaw(frame: string): void {
    try {
      this.socket?.send(frame);
    } catch {
      // A closed socket is handled by the close listener.
    }
  }

  /** Schedules a reconnect with the backoff. */
  protected scheduleReconnect(): void {
    if (this.closed || this.reconnectTimer) return;

    this.attempts += 1;
    const delay = this.backoff(this.attempts);

    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
  }

  /** Reconnects at once when the tab becomes visible. */
  protected onVisibilityChange = (): void => {
    if (typeof document !== 'undefined' && document.hidden) return;
    if (this.closed || this.connected) return;

    this.connect();
  };

  /**
   * Reconnects when the page is restored from the back/forward cache.
   *
   * A page restored from the BFCACHE comes back with its JavaScript state
   * intact — including `this.connected`, which still says "connected"
   * because nothing told the page that the socket died while it was in the
   * cache. The browser does not fire `visibilitychange` for a bfcache
   * restore, so the `visibilitychange` handler above never runs, and the
   * page sits there with a socket that is gone: no events, no recovery, and
   * no reconnect.
   *
   * Upstream's `flarum/realtime` handles this with a `pageshow` listener
   * and a `persisted` check, and FORCES a reconnect — it does not ask
   * whether the socket is still open, because the socket is a Pusher
   * instance that may be alive but stale (its channels were bound to a
   * connection the browser has since torn down).
   *
   * The forced reconnect is what makes this correct rather than merely
   * defensive: the recovery position is re-sent on the new socket, so the
   * channel's history replays what was missed.
   */
  protected onPageShow = (event: Event): void => {
    // `persisted` is the bfcache flag. It is read off the event rather than
    // typed as a `PageTransitionEvent`, because the DOM lib's
    // `DocumentEventMap` does not carry `pageshow` — so the narrower type
    // is not assignable to the listener signature the overload accepts.
    const persisted = (event as Event & { persisted?: boolean }).persisted;
    if (!persisted) return;
    if (this.closed) return;

    this.reconnect();
  };

  /**
   * Replaces the socket with a fresh one.
   *
   * The old socket is closed and a new connection is opened, so the
   * channels are re-subscribed on a live socket — and each channel's
   * recovery position is re-sent with the subscribe, which is what makes the
   * server replay what was missed.
   */
  protected reconnect(): void {
    // The channels are marked not-live FIRST, so the next socket subscribes
    // them again.
    //
    // The close handler does the same thing, but it runs when the socket
    // closes — which is AFTER `connect()` has already opened the new one.
    // Without this, the new socket's subscribe is skipped (the channel is
    // still marked live from the old one), and the page ends up connected to
    // a socket it is subscribed to nothing on.
    for (const state of this.channels.values()) state.live = false;

    const socket = this.socket;
    this.socket = null;
    this.connected = false;

    // A pending reconnect timer would fire a second connection.
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }

    try {
      socket?.close();
    } catch {
      // A socket that is already gone is the normal case here.
    }

    this.attempts = 0;
    this.connect();
  }
}

/** Projects a join/leave `ClientInfo` onto the forum's presence user. */
function presenceOf(info: any): PresenceUser | null {
  if (!info || typeof info.client !== 'string') return null;

  const connInfo = (info.conn_info ?? {}) as Record<string, unknown>;

  return {
    client: info.client,
    user: typeof info.user === 'string' ? info.user : '',
    username: typeof connInfo.username === 'string' ? connInfo.username : '',
    avatar: typeof connInfo.avatar === 'string' ? connInfo.avatar : '',
  };
}
