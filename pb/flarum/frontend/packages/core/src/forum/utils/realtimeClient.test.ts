import { afterEach, beforeEach, describe, expect, it, jest } from '@jest/globals';

import RealtimeClient, { discussionChannel, FORUM_CHANNEL, realtimeUrl } from './realtimeClient';

/**
 * A WebSocket stand-in.
 *
 * The client never touches the DOM's WebSocket directly: it takes the
 * constructor as an option, which is what lets this suite drive the protocol
 * frame by frame instead of standing up a server.
 */
class FakeSocket {
  static instances: FakeSocket[] = [];

  static reset(): void {
    FakeSocket.instances = [];
  }

  static get last(): FakeSocket {
    return FakeSocket.instances[FakeSocket.instances.length - 1];
  }

  sent: string[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  closed = false;
  url: string;

  constructor(url: string) {
    this.url = url;
    FakeSocket.instances.push(this);
  }

  send(data: string): void {
    this.sent.push(data);
  }

  close(): void {
    this.closed = true;
    this.onclose?.();
  }

  /** Simulates the transport opening. */
  open(): void {
    this.onopen?.();
  }

  /** Delivers one frame (which may hold several newline-delimited messages). */
  deliver(...messages: unknown[]): void {
    const frame = messages.map((message) => JSON.stringify(message)).join('\n');
    this.onmessage?.({ data: frame } as MessageEvent);
  }

  /** The commands this socket received, parsed. */
  frames(): Array<Record<string, any>> {
    return this.sent.map((frame) => JSON.parse(frame));
  }
}

const options = () => ({
  url: 'ws://localhost/forum/realtime/websocket',
  WebSocketImpl: FakeSocket as unknown as typeof WebSocket,
  backoff: () => 0,
});

describe('RealtimeClient', () => {
  beforeEach(() => {
    FakeSocket.reset();
    jest.useFakeTimers();
  });

  afterEach(() => {
    jest.useRealTimers();
  });

  it('completes the handshake and subscribes with recovery', () => {
    const client = new RealtimeClient(options());

    client.subscribe(FORUM_CHANNEL, () => {});
    const socket = FakeSocket.last;

    expect(socket.url).toBe('ws://localhost/forum/realtime/websocket');

    socket.open();

    expect(socket.frames()[0]).toEqual({ connect: {}, id: 1 });
    expect(socket.frames()[1]).toEqual({
      subscribe: { channel: FORUM_CHANNEL, join_leave: true, recover: true },
      id: 2,
    });

    client.close();
  });

  it('dispatches a publication to the channel handlers', () => {
    const handler = jest.fn();
    const client = new RealtimeClient(options());

    client.subscribe(FORUM_CHANNEL, handler);
    const socket = FakeSocket.last;
    socket.open();
    socket.deliver({ id: 2, subscribe: { epoch: 'epoch-1', offset: 7 } });

    socket.deliver({
      push: {
        channel: FORUM_CHANNEL,
        pub: { data: { type: 'discussion.created', data: { discussionId: 'abc' } }, offset: 8 },
      },
    });

    expect(handler).toHaveBeenCalledWith({ type: 'discussion.created', data: { discussionId: 'abc' } });

    client.close();
  });

  it('answers a server ping so the connection stays open', () => {
    const client = new RealtimeClient(options());

    client.subscribe(FORUM_CHANNEL, () => {});
    const socket = FakeSocket.last;
    socket.open();
    socket.deliver({});

    expect(socket.sent).toContain('{}');

    client.close();
  });

  it('tracks presence from join and leave pushes', () => {
    const presence = jest.fn();
    const client = new RealtimeClient(options());
    const channel = discussionChannel('abc');

    client.onPresence(channel, presence);
    const socket = FakeSocket.last;
    socket.open();
    socket.deliver({ id: 2, subscribe: { epoch: 'e', offset: 0 } });

    expect(presence).toHaveBeenLastCalledWith([]);

    socket.deliver({
      push: {
        channel,
        join: { info: { client: 'c1', user: 'u1', conn_info: { username: 'alice', avatar: '/forum/avatars/u1' } } },
      },
    });

    expect(client.viewers(channel)).toEqual([{ client: 'c1', user: 'u1', username: 'alice', avatar: '/forum/avatars/u1' }]);

    socket.deliver({ push: { channel, leave: { info: { client: 'c1', user: 'u1' } } } });

    expect(client.viewers(channel)).toEqual([]);

    client.close();
  });

  it('resubscribes with the remembered position after a reconnect', async () => {
    const client = new RealtimeClient(options());

    client.subscribe(FORUM_CHANNEL, () => {});
    const first = FakeSocket.last;
    first.open();
    first.deliver({ id: 2, subscribe: { epoch: 'epoch-1', offset: 7 } });
    await Promise.resolve();

    // The connection drops; the client reconnects and must recover from 7.
    first.close();
    jest.runOnlyPendingTimers();

    const second = FakeSocket.last;
    expect(second).not.toBe(first);

    second.open();
    await Promise.resolve();

    const subscribe = second.frames().find((frame) => frame.subscribe);
    expect(subscribe?.subscribe).toEqual({
      channel: FORUM_CHANNEL,
      join_leave: true,
      recover: true,
      epoch: 'epoch-1',
      offset: 7,
    });

    client.close();
  });

  it('dispatches the publications a recovery returns', async () => {
    const handler = jest.fn();
    const client = new RealtimeClient(options());

    client.subscribe(FORUM_CHANNEL, handler);
    const socket = FakeSocket.last;
    socket.open();
    socket.deliver({
      id: 2,
      subscribe: {
        epoch: 'epoch-1',
        offset: 9,
        publications: [
          { offset: 8, data: { type: 'post.created', data: { postId: 'p8' } } },
          { offset: 9, data: { type: 'post.created', data: { postId: 'p9' } } },
        ],
      },
    });
    await Promise.resolve();

    expect(handler).toHaveBeenCalledTimes(2);
    expect(handler).toHaveBeenNthCalledWith(1, { type: 'post.created', data: { postId: 'p8' } });
    expect(handler).toHaveBeenNthCalledWith(2, { type: 'post.created', data: { postId: 'p9' } });

    client.close();
  });

  it('builds the websocket url from the mount path', () => {
    expect(realtimeUrl('/forum', { protocol: 'https:', host: 'example.com' } as Location)).toBe('wss://example.com/forum/realtime/websocket');
    expect(realtimeUrl('/memos/', { protocol: 'http:', host: 'localhost:8090' } as Location)).toBe('ws://localhost:8090/memos/realtime/websocket');
  });

  // The bfcache restore.
  //
  // A page restored from the back/forward cache comes back with its
  // JavaScript state intact — including `connected`, which still says
  // "connected" because nothing told the page the socket died while it was
  // in the cache. The browser fires NO `visibilitychange` for a bfcache
  // restore, so the visibility handler never runs: the page sits there with
  // a socket that is gone, receiving nothing and reconnecting never.
  //
  // Upstream's `flarum/realtime` handles it with a `pageshow` listener and
  // a `persisted` check, and forces a reconnect.
  it('reconnects when the page is restored from the back/forward cache', () => {
    const client = new RealtimeClient(options());
    client.subscribe(FORUM_CHANNEL, jest.fn());

    const first = FakeSocket.last;
    first.open();
    expect(client.isConnected).toBe(true);

    // The restore: the event says `persisted`, and the client's own state
    // still claims the socket is alive — which is the whole point.
    document.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }));

    // A NEW socket, because the old one is gone.
    expect(FakeSocket.instances.length).toBe(2);
    expect(first.closed).toBe(true);
    expect(FakeSocket.last).not.toBe(first);

    // And the channels are re-subscribed on it, so the recovery position is
    // re-sent and the server can replay what was missed.
    //
    // The subscribe goes out when the socket OPENS (the handshake and the
    // subscriptions follow it), so the socket is opened first.
    FakeSocket.last.open();
    expect(FakeSocket.last.frames().some((frame) => frame.subscribe?.channel === FORUM_CHANNEL)).toBe(true);

    client.close();
  });

  it('does not reconnect on a pageshow that is not a cache restore', () => {
    const client = new RealtimeClient(options());
    client.subscribe(FORUM_CHANNEL, jest.fn());

    FakeSocket.last.open();
    const sockets = FakeSocket.instances.length;

    // A plain pageshow (the first load of the page) is not a restore.
    document.dispatchEvent(new Event('pageshow'));

    expect(FakeSocket.instances.length).toBe(sockets);

    client.close();
  });
});
