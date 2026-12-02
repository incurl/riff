// The shared tag list.
//
// It is upstream `flarum/tags`'s `js/src/common/states/TagListState.ts`,
// and it is the ONE place the tag list lives.
//
// **THE POINT IS THAT EVERYBODY READS THE SAME LIST.** The tags page, the
// labels on a discussion, the sidebar's tag list and the tag filter all
// need the tags, and a list built per reader is a list built per
// request. Upstream hangs the state on the application
// (`app.tagList = new TagListState()`), so every reader shares one
// instance and one request.
//
// The state is per APPLICATION, not per request: it survives a route
// change, so walking from the tags page to a discussion does not fetch
// the list again.
//
// **THE APP IS THE COMMON PROXY**, not `flarum/forum/app`: the admin
// application has its own `app.tagList` (upstream sets one in each
// initialiser), and `flarum/common/app` is the proxy over `window.app`,
// so it is whichever application is running.
import app from 'flarum/common/app';

export default class TagListState {
  /**
   * The includes this state has already loaded.
   *
   * It is what makes `load()` cheap: a second call with the same
   * includes does not go to the server at all, and a call with MORE
   * includes asks only for what is missing.
   */
  loadedIncludes;

  /**
   * Load the tag list.
   *
   * @param {string[]} includes the relationships to load alongside the
   *   tags — upstream's `['children', 'lastPostedDiscussion', 'parent']`.
   * @returns {Promise<object[]>} the tags.
   */
  load(includes = []) {
    if (!this.loadedIncludes) {
      return this.query(includes);
    }

    const unloadedIncludes = includes.filter((include) => !this.loadedIncludes.has(include));

    if (unloadedIncludes.length === 0) {
      // Everything asked for is already in the store: no request.
      return Promise.resolve(app.store.all('tags'));
    }

    return this.query(unloadedIncludes);
  }

  /**
   * Fetch the tag list.
   *
   * @param {string[]} includes the relationships to load alongside the
   *   tags.
   * @returns {Promise<object[]>} the tags.
   */
  query(includes = []) {
    this.loadedIncludes ??= new Set();

    return app.store.find('tags', { include: includes.join(',') }).then((value) => {
      const tags = Array.isArray(value) ? value : [value];

      includes.forEach((include) => this.loadedIncludes.add(include));

      return tags;
    });
  }
}
