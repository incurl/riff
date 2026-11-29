// The Sitemap extension's admin initialiser.
//
// Upstream registers a CUSTOM PAGE for `fof/sitemap`, because the form is more
// than a list of inputs: it has a mode section that explains runtime generation
// versus a cached build, a "Rebuild sitemap" button, and the last build time.
// The page is registered with `Extend.Admin().page(...)`, and the admin
// application renders it INSTEAD of the plain settings list.
//
// The extension's id is `fof-sitemap`: the flattened form of the Go plugin's
// `fof/sitemap`. It is what the admin payload publishes as the extension id and
// what the bundle assigns itself under (`js/webpack.config.cjs`), and the two
// must match or the page is never reachable.
//
// The labels and help texts are plain strings rather than
// `app.translator.trans(...)` calls: this port vendors no upstream extension
// locale files, so a translation key would render as the key itself.
import Extend from 'flarum/common/extenders';
import SitemapSettingsPage from './admin/SitemapSettingsPage';

export const extend = [new Extend.Admin().page(SitemapSettingsPage)];
