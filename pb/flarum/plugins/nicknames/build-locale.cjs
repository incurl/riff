// Compile the nicknames extension's catalogue into the bundle the SPA loads.
//
// **AN EXTENSION WITHOUT A CATALOGUE RENDERS ITS RAW KEYS.** Every `trans()`
// in the bundle resolves against the translations the shell has added, and
// the shell adds the CORE catalogue plus the ACTIVE locale's — neither of
// which carries an extension's own namespace. Without this script the
// "Change nickname" button reads
// "flarum-nicknames.forum.settings.change_nickname_button" and the dialog's
// title reads its key: the nickname worked, and no label did.
//
// The rules (flattening, `=>` reference resolution, the per-frontend key
// filter) come from the core's `locale-compile.cjs`, shared on purpose — two
// copies would drift, and the reference resolution is load-bearing.
//
// The output is one script, `dist/forum-en.js`, which
// `scripts/build_flarum_spa.sh` stages into `ui/dist/plugins/nicknames/`.
const path = require('path');

const { compileLocale } = require('../../frontend/packages/core/locale-compile.cjs');

const ROOT = __dirname;

// The locale this catalogue is written in.
const LOCALE = 'en';

// The catalogue files, in load order.
const SOURCES = ['flarum-nicknames.yml'];

compileLocale({
  sources: SOURCES,
  localeDir: path.join(ROOT, 'locale'),
  outDir: path.join(ROOT, 'dist'),
  locale: LOCALE,
  log: (message) => console.log(message),
});
