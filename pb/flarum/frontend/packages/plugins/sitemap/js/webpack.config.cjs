// The Sitemap extension's webpack config.
//
// Same shape as the other first-party extensions: reuse the vendored Flarum
// config for its externals, babel preset and output directory, and override only
// the output library so the bundle assigns itself onto `flarum.extensions` under
// the id the bridge reads back.
//
// The id is `fof-sitemap` — the FLATTENED form of the Go plugin's id
// (`fof/sitemap`), which is also what the admin payload publishes as the
// extension id and what the settings page registers under. The three must agree:
// a bundle under any other key boots into `flarum.extensions` and is never read,
// so the extension's page is unreachable while the console stays clean.
//
// There is no `forum.js` entry: the sitemap is served by the server, and this
// port builds no forum-app code for it (`scripts/build_flarum_spa.sh` stages
// whichever entries exist).
const config = require('flarum-webpack-config');

module.exports = function () {
  const base = config();

  base.output.library = 'flarum.extensions["fof-sitemap"]';

  return base;
};
