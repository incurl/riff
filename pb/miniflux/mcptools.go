package miniflux

import (
	"strings"

	"github.com/incurl/riff/internal/mcptools"
)

// MCPTools returns the reader's MCP tool declarations.
//
// # Why declared rather than generated
//
// The MCP catalog is derived from the generated OpenAPI document, which covers
// the Connect surface. The reader is a port of Miniflux and speaks Miniflux's
// own REST dialect under `/flux/v1`, so it has no proto document to derive
// tools from and declares them here — next to the routes they call
// (`pb/miniflux/api/api.go` registers exactly these paths).
//
// # What the tools talk to
//
// The `/flux/v1` REST API, NOT the reader's HTML pages. That is deliberate:
// those pages are forms with a double-submit CSRF token, so a tool posting to
// one would be refused for a caller that cannot carry a cookie, and its answers
// are HTML. The API takes the MCP caller's own credentials, answers JSON, and
// applies the same per-user scoping the reader's UI does.
//
// # The credential
//
// Every tool needs a signed-in caller: a bearer token, either a PocketBase auth
// token or a riff `memos_pat_*` personal access token (`internal/pattoken` is
// the read side). Every result is scoped to that account — the store takes the
// user id from the request, so a tool cannot read, mark or delete another
// reader's feeds.
//
// An empty prefix means DefaultPrefix, so a caller that did not move the mount
// point does not have to repeat it.
func MCPTools(prefix string) []mcptools.Tool {
	base := normaliseMCPPrefix(prefix)
	api := base + "/v1"

	return []mcptools.Tool{
		{
			Name:  "miniflux_list_feeds",
			Title: "List subscribed feeds",
			Description: "List the caller's feed subscriptions with their category, site URL, last check time, " +
				"refresh interval and any parse error. Needs a signed-in caller (bearer token or personal access token).",
			Method: "GET",
			Path:   api + "/feeds",
		},
		{
			Name:  "miniflux_feed_counters",
			Title: "Unread counters per feed",
			Description: "The reader's unread totals: a feed count and an unread count per feed, for a sidebar " +
				"or a summary. Needs a signed-in caller.",
			Method: "GET",
			Path:   api + "/feeds/counters",
		},
		{
			Name:        "miniflux_list_categories",
			Title:       "List categories",
			Description: "List the caller's categories with their titles. A feed subscription is created in one of these, so read this before subscribing. Needs a signed-in caller.",
			Method:      "GET",
			Path:        api + "/categories",
		},
		{
			Name:        "miniflux_get_entry",
			Title:       "Read one article",
			Description: "One article with its full sanitized body, author, publication date and read/bookmark state. Needs a signed-in caller.",
			Method:      "GET",
			Path:        api + "/entries/{entryID}",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("entryID", "The article id, as listed by miniflux_list_entries."),
			},
		},
		{
			Name:  "miniflux_fetch_entry_content",
			Title: "Fetch an article's original page",
			Description: "Re-scrape one article's full text from its own URL and return it, using the feed's scraper rules when it has them. " +
				"Useful for a feed that publishes only summaries. Needs a signed-in caller.",
			Method: "GET",
			Path:   api + "/entries/{entryID}/fetch-content",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("entryID", "The article id."),
			},
		},
		{
			Name:        "miniflux_list_entries",
			Title:       "List articles",
			Description: "List the caller's articles, newest first by default, with a total for paging. Filter by status, feed, category, bookmark or search text. Needs a signed-in caller.",
			Method:      "GET",
			Path:        api + "/entries",
			Parameters: []mcptools.Parameter{
				{
					Name:        "status",
					In:          "query",
					Description: "`unread` or `read`. Omit for both.",
					Schema:      map[string]any{"type": "string", "enum": []string{"unread", "read"}},
				},
				mcptools.QueryParameter("feed_id", "Only articles from this feed (its id, as listed by miniflux_list_feeds)."),
				mcptools.QueryParameter("category_id", "Only articles in this category."),
				{
					Name:        "starred",
					In:          "query",
					Description: "`true` for bookmarks only, `false` to exclude them, omit for both.",
					Schema:      map[string]any{"type": "boolean"},
				},
				mcptools.QueryParameter("search", "Substring match against the title and the body."),
				{
					Name:        "limit",
					In:          "query",
					Description: "How many articles to return (default 100).",
					Schema:      map[string]any{"type": "integer", "minimum": 1},
				},
				{
					Name:        "offset",
					In:          "query",
					Description: "How many articles to skip, for paging.",
					Schema:      map[string]any{"type": "integer", "minimum": 0},
				},
				{
					Name:        "order",
					In:          "query",
					Description: "Sort column: `published_at` (default), `changed_at` or `created_at`.",
					Schema:      map[string]any{"type": "string"},
				},
				{
					Name:        "direction",
					In:          "query",
					Description: "`desc` (default) or `asc`.",
					Schema:      map[string]any{"type": "string", "enum": []string{"desc", "asc"}},
				},
			},
		},
		{
			Name:        "miniflux_update_entries",
			Title:       "Mark articles read or unread",
			Description: "Set the read state of many articles in one call. A bulk change: the previous state is not recorded, so read the articles first if it matters.",
			Method:      "PUT",
			Path:        api + "/entries",
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"entry_ids", "status"},
					"properties": map[string]any{
						"entry_ids": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string"},
							"description": "The article ids to change.",
						},
						"status": map[string]any{
							"type":        "string",
							"enum":        []string{"read", "unread"},
							"description": "The state to set.",
						},
					},
				},
			},
		},
		{
			Name:        "miniflux_bookmark_entry",
			Title:       "Toggle an article's bookmark",
			Description: "Flip one article's bookmark flag. It is a TOGGLE, not a set: calling it twice returns to the starting state.",
			Method:      "PUT",
			Path:        api + "/entries/{entryID}/bookmark",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("entryID", "The article id."),
			},
		},

		{
			Name:        "miniflux_create_category",
			Title:       "Create a category",
			Description: "Create a category for the caller. A new feed subscription is created inside one, so this is the first step when there is none. Needs a signed-in caller.",
			Method:      "POST",
			Path:        api + "/categories",
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"title"},
					"properties": map[string]any{
						"title": map[string]any{"type": "string", "description": "The category's title."},
					},
				},
			},
		},
		{
			Name:  "miniflux_discover_feeds",
			Title: "Find the feeds a site publishes",
			Description: "Given a site URL, return the feeds it advertises — from its HTML, its YouTube or GitHub URL, " +
				"the operator's RSS-Bridge instance, or the well-known paths. Read-only: it does NOT subscribe. Needs a signed-in caller.",
			Method: "POST",
			Path:   api + "/discover",
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"url"},
					"properties": map[string]any{
						"url": map[string]any{"type": "string", "description": "The site to inspect, not necessarily a feed URL."},
					},
				},
			},
		},
		{
			Name:  "miniflux_subscribe_feed",
			Title: "Subscribe to a feed",
			Description: "Subscribe the caller to a feed URL, inside a category (see miniflux_list_categories). " +
				"Fetching happens asynchronously on the instance's queue, so the articles appear a moment after this returns. A URL already subscribed answers 409.",
			Method: "POST",
			Path:   api + "/feeds",
			Body: &mcptools.Body{
				Required: true,
				Schema: map[string]any{
					"type":     "object",
					"required": []string{"feed_url", "category_id"},
					"properties": map[string]any{
						"feed_url":    map[string]any{"type": "string", "description": "The feed's URL."},
						"category_id": map[string]any{"type": "string", "description": "The category to file it under."},
						"title":       map[string]any{"type": "string", "description": "An optional title override."},
					},
				},
			},
		},
		{
			Name:        "miniflux_refresh_feed",
			Title:       "Refresh one feed",
			Description: "Queue an immediate fetch of one feed instead of waiting for its schedule. The fetch runs in the background; poll miniflux_list_feeds for the new check time.",
			Method:      "PUT",
			Path:        api + "/feeds/{feedID}/refresh",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("feedID", "The feed id, as listed by miniflux_list_feeds."),
			},
		},
		{
			Name:        "miniflux_delete_feed",
			Title:       "Unsubscribe from a feed",
			Description: "Delete a feed AND its stored articles. Destructive and not recoverable — a re-subscribe starts from the articles the feed currently publishes.",
			Method:      "DELETE",
			Path:        api + "/feeds/{feedID}",
			Parameters: []mcptools.Parameter{
				mcptools.PathParameter("feedID", "The feed id, as listed by miniflux_list_feeds."),
			},
		},
	}
}

// normaliseMCPPrefix turns a caller's mount point into the form the paths use.
//
// It mirrors the wiki's helper: an empty value means DefaultPrefix, a trailing
// slash is dropped (the API paths add their own), and a missing leading slash is
// added, because a prefix without one produces a path that resolves against
// nothing.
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
