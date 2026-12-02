// The Subscriptions extension's admin entry point.
//
// Upstream's `flarum/subscriptions` registers NO admin settings. Its
// three switches — `followAfterReply`, `followAfterCreate` and
// `flarum-subscriptions.notify_for_all_posts` — are PER-USER
// PREFERENCES (upstream's `Extend\User()->registerPreference`), and
// they live on the forum's settings page, not on the extension's admin
// page.
//
// The `notify_for_all_posts` preference is NOT registered: this port
// notifies every follower of every reply, so the switch would toggle
// nothing — and a control that changes nothing is worse than no
// control.
//
// The entry exists (the webpack config builds every entry it finds) and
// contributes nothing. The admin bundle is still served, so the
// extension's page loads without a 404 for a script that was declared
// and never built.
//
// A named export, not a default: the boot shell reads
// `flarum.extensions[id].extend`, so a default export would sit
// behind a `default` key and never be seen.
export const extend = [];
