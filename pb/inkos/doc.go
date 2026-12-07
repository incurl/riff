package inkos

// # InkOS inside riff: the concept map
//
// This file is the mapping an engineer needs in order to move between the original
// InkOS source (`packages/core/src/…`, TypeScript) and this Go port. It is
// deliberately a document rather than a summary in a commit message: the mapping
// is the thing that has to stay true.
//
// ## The one rule that shapes everything
//
// > The JSON files on disk are the ONLY authoritative truth. Markdown projections
// > are derived views. Database rows are bookkeeping.
//
// Everything below is a consequence of that rule.
//
// ## Where a concept lives
//
//	InkOS concept                     This port
//	--------------------------------  ---------------------------------------------
//	book folder `works/<id>/`         pb_data/storage/inkos/books/<record-id>/
//	                                  (folder name IS the registry record id)
//	`book.json`                       inkos_books row (registry + metadata only)
//	story/state/*.json                UNCHANGED, on disk, authoritative
//	                                — manifest.json / current_state.json /
//	                                  hooks.json / chapter_summaries.json
//	story/*.md projections            UNCHANGED, on disk, DERIVED (rendered by
//	                                  core/state.Render* on every save)
//	story/snapshots/<n>/state/*.json  UNCHANGED, taken before each delta
//	Zod `.strict()` schemas           core/state structs + DecodeStrict
//	                                  (unknown field = error, like Zod strict)
//	`applyRuntimeStateDelta`          core/state.ApplyDelta (patch-only mutation)
//	`arbitrateRuntimeStateDeltaHooks` core/state hook merge rules (supersede,
//	                                  resolve, defer; see mergeHookRecord)
//	`commitAtomicFileSet`             core/fsatomic.Commit (staging + journal +
//	                                  backups + crash recovery)
//	`state-projections.ts`            core/state/project.go (byte-compatible)
//	sessions / auth                   PocketBase auth; no InkOS user concept
//	users table                       the shared `users` collection
//
// ## The pipeline
//
// Upstream's runner (`packages/core/src/pipeline/runner.ts`) sequences:
//
//	Architect (foundation) → Planner → Composer → Writer → Settler → Auditor → Reviser
//
// The task brief lists "Planner → Composer → Architect → Writer → Settler /
// Reflector → Normalizer → Auditor → Reviser". Two of those names have NO
// counterpart in the source: there is no `Reflector` and no `Normalizer` agent. The
// nearest real stages are the writer's `settleChapterState` (which is the
// "settler"), the continuity auditor (`ContinuityAuditor`), and the reviser.
//
// Because the brief also says the original source is the single source of truth
// where they disagree, this port follows the SOURCE. Where the ordering genuinely
// matters — the foundation (Architect) must exist before a chapter can be planned,
// and the settler must run before the auditor so the auditor sees settled state —
// the order above is the one to implement.
//
// ## Persistence boundaries, restated as prohibitions
//
//   - No handler may read story state from a database row: there is none to read.
//   - No code path may write current_state.json except core/state.Save, which is
//     reached only through ApplyDelta.
//   - No projection may be parsed. A projection that disagrees with the JSON is
//     stale; rebuild it.
//   - No search index may be authoritative. It is rebuildable from the JSON by
//     definition, and a rebuild may be dropped and re-run at any time.
//   - No chapter number may skip: ApplyDelta refuses a gap with
//     STATE_PROJECTION_GAP, because a skipped projection loses the facts of the
//     chapters in between.
//
// ## What this adapter exposes today
//
//	GET  /ink/health                              public liveness
//	GET  /ink/api/books                           the caller's books
//	POST /ink/api/books                           register a book + create its folder
//	GET  /ink/api/books/{id}                      registry row + state summary
//	GET  /ink/api/books/{id}/state                the authoritative snapshot (JSON)
//	GET  /ink/api/books/{id}/projections          the derived Markdown views
//	POST /ink/api/books/{id}/delta                apply a PATCH (the only truth write)
//	POST /ink/api/books/{id}/rollback/{n}         restore a chapter snapshot
//	POST /ink/api/books/{id}/chapters/{n}/write   ENQUEUE a chapter (202: it does not exist yet)
//	POST /ink/api/books/{id}/import               import an EPUB's chapters (binary body)
//	GET  /ink/api/books/{id}/events               the run's progress stream
//	GET  /ink/api/books/{id}/export.epub          export the book as an EPUB
//	GET  /ink/api/books/{id}/translations          list translation projects
//	POST /ink/api/books/{id}/translations          create one from the book's chapters
//	POST /ink/api/books/{id}/translations/run      ENQUEUE the translation (resumable)
//	POST /ink/api/books/{id}/reconstruct           ENQUEUE a manuscript reconstruction
//	GET  /ink/api/books/{id}/reconstruction        what the reconstruction found
//	GET  /ink/api/books/{id}/styles                the book's style references
//	POST /ink/api/books/{id}/styles                store + analyse a reference
//	GET  /ink/api/skills[/{id}]                   the declared skill catalogue
//	GET  /ink/api/settings, PUT /ink/api/settings the model configuration (administrators only)
//
// The delta endpoint is the whole TRUTH mutation surface. There is deliberately no
// endpoint that accepts a snapshot: an agent may propose facts and hooks, and the
// core decides whether the book accepts them.
//
// The endpoints that place a PROSE write on the queue answer 202 rather than 200 —
// a chapter, a translation run and a reconstruction are minutes of model calls, so
// the caller polls the book (or the events stream) rather than holding a request
// open. Everything else answers synchronously because everything else is a
// transform of files already on disk.
