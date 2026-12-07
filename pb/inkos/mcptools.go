package inkos

import (
	"strings"

	"github.com/incurl/riff/internal/mcptools"
)

// MCPTools returns the writing module's MCP tool declarations.
//
// # Why declared rather than generated
//
// The MCP catalog is derived from the generated OpenAPI document, which covers the
// Connect surface. This module serves its own REST dialect under `/ink/api`, so it
// has no proto document to derive tools from and declares them here — next to the
// routes they call (`routes.go` registers exactly these paths).
//
// # The tools are the only way an agent can reach a book
//
// Note what is offered and what is not: a tool to read the truth, a tool to propose
// a PATCH, and a tool to roll a chapter back. There is NO tool that writes a
// snapshot. The patch endpoint is the single mutation surface, exactly as it is for
// an HTTP caller — so an agent's influence on the author's book is a delta the core
// validates, the same guarantee the pipeline gives a model, held at the tool boundary
// too.
//
// A chapter write is QUEUED, so `inkos_write_chapter` answers 202 and the caller polls
// `inkos_get_book`. That is not a limitation to work around: a chapter is minutes of
// model calls, and a tool call that blocked for them would time out.
//
// An empty prefix means DefaultPrefix.
func MCPTools(prefix string) []mcptools.Tool {
	base := normaliseMCPPrefix(prefix)
	api := base + "/api"

	return []mcptools.Tool{
		{
			Name:  "inkos_list_books",
			Title: "List books",
			Description: "List the caller's book projects with their status and target length. " +
				"Needs a signed-in caller (a PocketBase auth token or a riff personal access token).",
			Method: "GET",
			Path:   api + "/books",
		},
		{
			Name:  "inkos_create_book",
			Title: "Create a book",
			Description: "Register a book and create its on-disk workspace. The folder is laid out exactly as " +
				"native InkOS lays a book out, so the author can git-init and diff it.",
			Method: "POST",
			Path:   api + "/books",
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"title"},
					"properties": map[string]any{
						"title":              map[string]any{"type": "string", "description": "The book's display title."},
						"language":           map[string]any{"type": "string", "enum": []string{"zh", "en"}, "description": "The prose language (default zh)."},
						"target_chapters":    map[string]any{"type": "integer", "minimum": 1},
						"chapter_word_count": map[string]any{"type": "integer", "minimum": 1},
					},
				},
			},
		},
		{
			Name:        "inkos_get_book",
			Title:       "Read a book's status",
			Description: "One book's registry row plus a summary of its state: the last settled chapter, the hook and summary counts, and the language. Use `last_applied_chapter` to see whether a queued chapter has landed.",
			Method:      "GET",
			Path:        api + "/books/{bookID}",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id, as listed by inkos_list_books."),
			},
		},
		{
			Name:  "inkos_read_state",
			Title: "Read the authoritative state",
			Description: "The book's TRUTH as JSON: the manifest, the current facts, the hook pool and the chapter " +
				"summaries. This is what the pipeline reasons from, and it is read-only.",
			Method: "GET",
			Path:   api + "/books/{bookID}/state",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
		},
		{
			Name:        "inkos_read_projections",
			Title:       "Read the Markdown views",
			Description: "The three derived Markdown views (current state, pending hooks, chapter summaries), rendered from the JSON truth. A convenience for a human reader; the JSON is authoritative.",
			Method:      "GET",
			Path:        api + "/books/{bookID}/projections",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
		},
		{
			Name:  "inkos_write_chapter",
			Title: "Write a chapter",
			Description: "Queue a chapter write through the full pipeline (plan, compose, draft, settle, audit, revise). " +
				"Answers 202: the chapter does not exist yet, so poll inkos_get_book for `last_applied_chapter`. " +
				"The chapter must be exactly one past the last settled one. Name a `style` to draft against an " +
				"analysed reference's guide (see inkos_create_style_reference); an unknown reference is refused.",
			Method: "POST",
			Path:   api + "/books/{bookID}/chapters/{chapter}/write",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
				mcptools.PathParameter("chapter", "The chapter number to write."),
			},
			Body: &mcptools.Body{
				Schema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"brief":        map[string]any{"type": "string", "description": "The author's direction for this chapter."},
						"target_words": map[string]any{"type": "integer", "minimum": 1},
						"style": map[string]any{
							"type":        "string",
							"description": "A style reference's id under this book. Its analysed guide shapes HOW the chapter is written; the reference's own prose never reaches the model.",
						},
					},
				},
			},
		},
		{
			Name:  "inkos_apply_delta",
			Title: "Propose a state patch",
			Description: "Apply a state PATCH: fact upserts and expires, hook upserts, resolves and defers, and the chapter summary. " +
				"This is the ONLY mutation path — no tool writes a snapshot. The patch is validated before it is applied, " +
				"so a malformed one is refused and the book does not move.",
			Method: "POST",
			Path:   api + "/books/{bookID}/delta",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"delta"},
					"properties": map[string]any{
						"delta": map[string]any{
							"type":        "object",
							"description": "The RuntimeStateDelta: chapter, factOps, hookOps, newHookCandidates and optionally chapterSummary.",
						},
						"allow_reapply": map[string]any{
							"type":        "boolean",
							"description": "Permit patching a chapter that is already settled. Without it a reapply is refused as going backwards.",
						},
					},
				},
			},
		},
		{
			Name:        "inkos_rollback_chapter",
			Title:       "Roll a chapter back",
			Description: "Restore the truth as it stood before a chapter was settled, from the snapshot taken before the run. Use it to undo a chapter whose audit failed.",
			Method:      "POST",
			Path:        api + "/books/{bookID}/rollback/{chapter}",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
				mcptools.PathParameter("chapter", "The chapter whose snapshot to restore."),
			},
		},
		{
			Name:  "inkos_create_translation",
			Title: "Start a translation",
			Description: "Create a translation project for a book from the book's own chapters. The source is never " +
				"overwritten: the source chapters live under source/ and the translations under translated/, so the " +
				"text the translation is checked against is always there.",
			Method: "POST",
			Path:   api + "/books/{bookID}/translations",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"target_language"},
					"properties": map[string]any{
						"target_language": map[string]any{"type": "string", "description": "The language to translate into."},
						"title":           map[string]any{"type": "string", "description": "The project's title."},
						"segment_max_chars": map[string]any{
							"type":        "integer",
							"minimum":     1,
							"description": "How many characters one segment holds (default 1200).",
						},
					},
				},
			},
		},
		{
			Name:  "inkos_run_translation",
			Title: "Translate a book",
			Description: "Translate the book's pending segments. The run is enqueued and resumes: a segment with a " +
				"translation is left alone, so a run that was interrupted continues rather than starting over.",
			Method: "POST",
			Path:   api + "/books/{bookID}/translations/run",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
		},
		{
			Name:  "inkos_reconstruct_book",
			Title: "Reconstruct a book's state",
			Description: "Reconstruct a book's facts, hooks and chapter summaries from the prose it already has, " +
				"so the pipeline has something to continue against. Every claim cites the text it rests on, and a " +
				"contradiction is marked rather than resolved.",
			Method: "POST",
			Path:   api + "/books/{bookID}/reconstruct",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
		},
		{
			Name:  "inkos_read_reconstruction",
			Title: "Read a reconstruction report",
			Description: "Report what a reconstruction found: the facts, the hooks, the contradictions it kept, and " +
				"the claims the text did not settle.",
			Method: "GET",
			Path:   api + "/books/{bookID}/reconstruction",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
		},
		{
			Name:  "inkos_create_style_reference",
			Title: "Analyse a reference's style",
			Description: "Store a reference text and analyse its style into transferable craft: narrative distance, " +
				"sentence rhythm, dialogue behaviour, detail selection. The fingerprint carries none of the " +
				"source's names, wording or scene order.",
			Method: "POST",
			Path:   api + "/books/{bookID}/styles",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("bookID", "The book id."),
			},
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"id", "text"},
					"properties": map[string]any{
						"id":   map[string]any{"type": "string", "description": "The reference's id: a name, not a path."},
						"text": map[string]any{"type": "string", "description": "The reference prose."},
					},
				},
			},
		},
	}
}

// normaliseMCPPrefix turns a caller's mount point into the form the paths use.
//
// It mirrors the wiki's and the reader's helper: an empty value means DefaultPrefix,
// a trailing slash is dropped, and a missing leading slash is added — a prefix
// without one produces a path that resolves against nothing.
func normaliseMCPPrefix(prefix string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(prefix), "/")
	if trimmed == "" {
		return DefaultPrefix
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return trimmed
}
