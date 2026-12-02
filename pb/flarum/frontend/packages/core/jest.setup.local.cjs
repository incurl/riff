// The globals Mithril (and the vendored components) expect.
//
// The upstream `@flarum/jest-config` does the same in its setup-env.js;
// this file is the local equivalent, minus the Flarum-specific globals
// these component tests do not need.
const m = require('mithril');

global.window = global.window || {};
global.window.m = m;
global.window.testing = true;
global.window.scrollTo = () => {};
global.window.matchMedia = () => ({
  addListener: () => {},
  removeListener: () => {},
  addEventListener: () => {},
  removeEventListener: () => {},
});
global.m = m;

// The common `app` singleton is a Proxy over the forum application.
// A component test has no application, so a minimal stub stands in: the
// Icon component reads `app.forum.attribute(...)`, and the Alert
// component reads the translator.
global.window.flarum = { extensions: {}, reg: { all: () => [] } };
global.app = {
  forum: { attribute: () => null },
  translator: { trans: (key) => key },
  session: { user: null },

  // `Application.route` builds a URL from the route table, and a tag's label
  // goes through it (`helpers.js::tagPath`) because the PREFIXED url is what
  // the real application produces. The stub therefore carries the route the
  // tags extension registers, so the helper behaves as it does in the app.
  routes: { tag: { path: '/t/:tags' } },

  route(name, params = {}) {
    const route = this.routes[name];

    if (!route) throw new Error(`Route '${name}' does not exist`);

    const url = route.path.replace(/:([^/]+)/g, (match, key) => `${params[key]}`);
    const prefix = this.forum.attribute('basePath') ?? '';

    return prefix + url;
  },
};
