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
// # The layout
//
//	model/        the domain types (a LEAF: the readers and the store both need
//	              them, so they cannot live here)
//	store.go      the PocketBase collections, record<->model conversion
//	repository.go the queries
//	entry_query.go the entry filter
//	adapter.go    the store adapted to the readers' interfaces
//	settings.go   the central configuration (a stored row, cached on app.Store)
//	scheduler.go  the cron tick that enqueues the due feeds
//	jobs.go       the Backlite worker, and the Module that holds the services
//	status.go     GET /status (the operator's view)
//	routes.go     the mount table
//	reader/       the ported reading engine (see reader's own packages)
//	ui/           the web interface, its assets and the OPML tool
//	template/     the template engine, with upstream's 31 views
//	locale/       the translation catalogues (24 languages)
//
// # What is NOT ported
//
// The Fever API and the Google Reader API (each needs its own credential model
// and wire format), WebAuthn and OAuth2/OIDC (PocketBase owns credentials,
// including OAuth2 — a second implementation would be weaker), the 30+
// third-party integrations (each is one HTTP POST, ported on demand), Miniflux's
// own CLI and Prometheus metrics.
//
// RSS-Bridge IS ported, because it is part of feed DETECTION rather than one of
// those delivery integrations: without it a site that publishes no feed of its
// own is reported as having none, which is a wrong answer rather than a missing
// feature. Its URL and token are INSTANCE settings here (upstream keeps them per
// user on the integration page), for the same reason — a setting with no form is
// a setting nobody can change. See reader/rssbridge.
//
// THE ADMINISTRATIVE UI IS ALSO ABSENT: user management, API keys, sessions and
// the integration page all edit tables this port does not have. A screen that
// edits a table the port does not have is a page that cannot save, so those
// routes are not mounted — and the navigation that remains is the navigation
// that works.
//
// See DECISIONS.md for the reasoning behind each, and what adding one would
// require.
package miniflux
