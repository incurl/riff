// Package umbrella composes the instance's MODULE TITLES.
//
// One riff instance serves several modules — the memos SPA, the forum, the wiki
// — and each of them has its own name (the memos server name, `forum_title`,
// the wiki's `siteName`). An operator who runs them as one site wants the
// browser tab to say so, so an admin can set an UMBRELLA name in the memos
// system settings, and every module title is then rendered as
//
//	{umbrella}::{module title}
//
// The setting is blank by default, and a blank umbrella leaves every title
// exactly as its own module spells it — this package is a prefix, never a
// rename.
//
// # Where the value lives
//
// It is a field on the memos GENERAL instance setting (`umbrella_name`), which
// is the instance's own "system" surface: one admin edits it, in the page the
// operator already uses for the server name and the registration switches. Every
// module reads it from there, so the three titles cannot disagree about the
// prefix.
//
// # Why a shared package
//
// The composition has to be identical in three code bases (Go server-side for
// the forum document and the wiki's shell, Go again for the wiki's branding
// response, and the React SPA for `document.title`). Two copies of
// "trim, fall back, do not double-prefix" drift; this one lives below all of
// them and the SPA has the same rule in `web/src/lib/module-title.ts`.
package umbrella
