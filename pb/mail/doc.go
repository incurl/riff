// Package mail is the one place the instance sends email from.
//
// Everything goes through PocketBase's own mailer
// (`app.NewMailClient()`), which means one SMTP configuration, one sender
// identity, one `OnMailerSend` hook, and PocketBase's own system mail
// (password resets, verification links) uses exactly what the forum and the
// memos inbox use.
//
// # Why this package exists
//
// Two admin surfaces want to write that configuration — the memos settings
// page (`instance/settings/NOTIFICATION`, a Memos-shaped body with
// `use_tls`/`use_ssl`) and the forum admin's Mail page (Flarum-shaped
// `mail_*` settings). Neither shape is PocketBase's, so both are translated
// here into the single `core.SMTPConfig` + `core.MetaConfig` pair the mailer
// actually reads. The last writer wins: an operator configures mail in ONE
// place, and whichever page they use takes effect for the whole instance.
//
// # What this replaces
//
// `internal/email` used to carry its own `net/smtp` client, its own
// `use_ssl`/`use_tls` branches and its own drop-on-full async queue. That is
// gone: the transport is PocketBase's, and the asynchrony is `pb/jobs`, which
// is durable and retried instead of a buffered channel.
package mail
