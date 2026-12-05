// Package miniflux is a port of the Miniflux v2 feed reader
// (https://miniflux.app, Apache-2.0) onto PocketBase, mounted at /flux.
//
// Miniflux is a self-hosted RSS/Atom/JSON-Feed reader: it polls feeds on a
// schedule, stores the entries, and gives each reader an unread list, a
// history, a starred list and a set of preferences. This package keeps that
// behaviour and replaces the parts that assumed Miniflux owns the process:
//
//   - Miniflux's PostgreSQL schema is replaced by six PocketBase collections
//     (`miniflux_feeds`, `miniflux_entries`, `miniflux_categories`,
//     `miniflux_icons`, `miniflux_entry_tombstones`, `miniflux_user_prefs`),
//     created by pb/migrations/1970000000_create_miniflux_collections.go.
//
//   - Miniflux's user, session and API-key tables are GONE. A PocketBase
//     `users` record IS a Miniflux feed user, a PocketBase superuser IS an
//     administrator, and the API credential is either a PocketBase auth token
//     or a riff `memos_pat_*` personal access token. Nothing here mints a
//     session of its own.
//
//   - Miniflux's own worker pool and scheduler goroutine are GONE. Every feed
//     refresh is a Backlite task on riff's existing queue (pb/jobs), and the
//     "which feeds are due" scan is a PocketBase cron job. There is no second
//     poller, no second worker lifecycle and no second shutdown path.
//
//   - Miniflux's 4,500-line environment-variable configuration is replaced by
//     a settings row in PocketBase's `instance_settings`, editable from the
//     admin panel. Environment variables survive only as deployment-level
//     fallbacks.
//
// # The mount path
//
// Everything is served under /flux by [Register]. Upstream already supports a
// `BASE_URL` prefix, so the UI templates and the REST API are handed the base
// path rather than forked; the port's job is to make sure nothing bypasses it
// (see routes.go for the method-less-pattern trap the SPA catch-all sets).
//
// # What is NOT ported
//
// The Fever API, the Google Reader API, WebAuthn, OAuth2/OIDC, the 30+
// third-party integrations, Prometheus metrics and Miniflux's own CLI. See
// the design notes in DECISIONS.md for why each is absent and what would be
// needed to add it. PocketBase already owns credentials (including OAuth2), so
// re-implementing them here would be a second, weaker auth system.
package miniflux
