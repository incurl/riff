// Compile the Points Ledger extension's catalogue into the bundle the SPA
// loads.
//
// The extension is NOT a language pack: it has its own code bundle, and
// the catalogue is an ADDITION to whatever the active locale's bundle
// already carries.
//
// The rules (flattening, `=>` reference resolution, the per-frontend key
// filter) come from the core's `locale-compile.cjs`, which is shared on
// purpose: two copies would drift.
//
// The output is two scripts — `dist/forum-en.js` (the `*.forum.*` keys) and
// `dist/admin-en.js` (the `*.admin.*` keys, of which there are none). The Go
// side declares `Locale: "plugins/ledger/forum-en.js"`, and
// `scripts/build_flarum_spa.sh` runs this and stages both into
// `ui/dist/plugins/ledger/`.
const path = require('path');

const { compileLocale } = require('../../frontend/packages/core/locale-compile.cjs');

const ROOT = __dirname;

// The locale this catalogue is written in.
//
// The extension's own catalogue is English; a translation belongs in the
// language pack, which compiles the extension's catalogue into its own
// bundle for that language.
const LOCALE = 'en';

const SOURCES = ['flarum-ledger.yml'];

compileLocale({
  sources: SOURCES,
  localeDir: path.join(ROOT, 'locale'),
  outDir: path.join(ROOT, 'dist'),
  locale: LOCALE,
  log: (message) => console.log(message),
});
