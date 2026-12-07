// The Points Ledger extension's webpack config.
//
// Same shape as the other first-party extensions: reuse the vendored
// Flarum config for its externals, its babel preset and its output
// directory, and override only the output library so the bundle assigns
// itself onto `flarum.extensions` under the id the boot reads back.
//
// **THE ID IS `riff-ledger`, AND IT IS DERIVED FROM THE COMPOSER NAME.**
// `composer.json` says `riff/ledger`; the shell's
// `app.bootExtensions(flarum.extensions)` reads the key
// `riff-ledger`, and `pluginBundles.test.ts` names the same pair. A
// bundle that assigned itself under any other key would load, run, and
// contribute nothing — the extension would simply not exist to the app.
const config = require('flarum-webpack-config');

module.exports = function () {
  const base = config();

  base.output.library = 'flarum.extensions["riff-ledger"]';

  return base;
};
