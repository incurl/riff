// The shared tag list.
//
// The state is upstream `flarum/tags`'s `js/src/common/states/TagListState.ts`,
// and it exists so that every reader of the tag list shares ONE request.
//
// The three things pinned here are the three a reader's click depends on:
//
//   - the FIRST load asks the server;
//   - a second load with the SAME includes does NOT — the list is already
//     in the store, and a second request is a second copy of the same rows;
//   - a load with MORE includes asks only for what is missing.
//
// A state that re-fetched on every call would be a request per discussion
// on a listing, which is the cost the state exists to remove.
const TagListState = require('./TagListState').default;

/**
 * A store that records what it was asked for.
 */
function stubStore(tags = []) {
  const calls = [];

  return {
    calls,
    all: () => tags,
    find: (type, params) => {
      calls.push({ type, params });

      return Promise.resolve(tags);
    },
  };
}

/**
 * Install a stub application.
 *
 * The state reads `app.store` and nothing else, so the stub is the whole
 * surface it touches.
 */
function withApp(store, run) {
  const previous = global.app;

  global.app = { store };

  try {
    return run();
  } finally {
    global.app = previous;
  }
}

describe('the tag list state', () => {
  it('asks the server the first time', async () => {
    const store = stubStore([{ id: 'a' }]);

    await withApp(store, () => new TagListState().load());

    expect(store.calls).toHaveLength(1);
    expect(store.calls[0].type).toBe('tags');
  });

  it('does not ask again for includes it already has', async () => {
    const store = stubStore([{ id: 'a' }]);
    const state = new TagListState();

    await withApp(store, () => state.load(['parent']));
    await withApp(store, () => state.load(['parent']));

    // ONE request for two loads: the second finds the include already
    // loaded and answers from the store.
    expect(store.calls).toHaveLength(1);
  });

  it('asks only for what is missing', async () => {
    const store = stubStore([{ id: 'a' }]);
    const state = new TagListState();

    await withApp(store, () => state.load(['parent']));
    await withApp(store, () => state.load(['parent', 'children']));

    expect(store.calls).toHaveLength(2);
    // The second request names only the include the first one did not
    // carry — a request for `parent` again would fetch it again.
    expect(store.calls[1].params.include).toBe('children');
  });

  it('answers from the store when everything asked for is loaded', async () => {
    const tags = [{ id: 'a' }];
    const store = stubStore(tags);
    const state = new TagListState();

    await withApp(store, () => state.load(['parent']));

    const loaded = await withApp(store, () => state.load(['parent']));

    expect(loaded).toEqual(tags);
    expect(store.calls).toHaveLength(1);
  });

  it('carries no includes when none are asked for', async () => {
    const store = stubStore([{ id: 'a' }]);

    await withApp(store, () => new TagListState().load());

    expect(store.calls[0].params.include).toBe('');
  });
});
