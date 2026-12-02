// The Subscriptions extension's webpack config.
//
// Same shape as the Tags extension: reuse the vendored Flarum config for
// its externals, babel preset and output directory, and override only
// the output library so the bundle assigns itself onto
// `flarum.extensions` under the id the bridge reads back.
//
// **THE ID MUST BE `flarum-subscriptions`.** It is derived from the
// composer name `flarum/subscriptions`, and it is also the extension's
// TRANSLATION NAMESPACE — so a composer name of anything else leaves the
// extension's strings in a namespace no catalogue loads, and every
// `trans()` call renders its raw key.
const config = require('flarum-webpack-config');

module.exports = function () {
  const base = config();

  base.output.library = 'flarum.extensions["flarum-subscriptions"]';

  return base;
};
