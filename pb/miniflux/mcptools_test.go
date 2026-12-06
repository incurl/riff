package miniflux

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/mcptools"
	"github.com/incurl/riff/pb/miniflux/model"
)

// TestMCPTools_PathsAreRouted pins the contract the MCP catalog relies on: every
// path a declared tool names is a route the reader actually serves.
//
// # Why this is not just "is it a 200"
//
// An unrouted path under `/flux/` is NOT a 404. The module registers the reader's
// root as a subtree pattern, so an unknown path under it answers the reader's own
// handler — a 302 to the login page — and in the real binary the Memos SPA's
// catch-all would answer `index.html` with a 200. Either way the MCP adapter is
// handed something that is not the API, so the assertion is on the SHAPE: JSON,
// and never a redirect or markup.
//
// The caller authenticates with a BEARER token, because that is what the MCP
// adapter forwards. It is the credential a tool call actually carries; a test
// using a session cookie would prove the routes exist while leaving the
// transport unexercised.
func TestMCPTools_PathsAreRouted(t *testing.T) {
	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	// The article's own URL is a closed loopback port on purpose. The module wires
	// a content fetcher unconditionally, so `fetch-content` really does try to
	// scrape — and a seeded PUBLIC url makes this test wait on the internet (it
	// took 9.7s before this). A loopback literal is refused by the SSRF guard with
	// no DNS and no connect.
	entry := &model.Entry{
		UserID:  user.Id,
		FeedID:  feed.ID,
		Title:   "An article",
		URL:     "http://127.0.0.1:1/mcp",
		Hash:    "mcp-hash",
		Status:  model.EntryStatusUnread,
		Content: "<p>body</p>",
	}
	require.NoError(t, store.CreateEntry(entry))

	token, err := user.NewAuthToken()
	require.NoError(t, err)

	mux := mountTestModule(t, app)

	for _, tool := range MCPTools("") {
		t.Run(tool.Name, func(t *testing.T) {
			path := tool.Path
			for _, parameter := range tool.Parameters {
				if parameter.In != "path" {
					continue
				}

				switch parameter.Name {
				case "feedID":
					path = strings.ReplaceAll(path, "{feedID}", feed.ID)
				case "entryID":
					path = strings.ReplaceAll(path, "{entryID}", entry.ID)
				default:
					// The id does not have to exist: a routed path answers a
					// JSON 404/403 for an unknown one, which is what the
					// assertion reads.
					path = strings.ReplaceAll(path, "{"+parameter.Name+"}", "000000000000000")
				}
			}

			recorded := apiCall(t, mux, tool.Method, path, "Bearer "+token, mcpTestBody(tool))
			shape := strings.TrimSpace(recorded.Body.String())

			assert.NotEqual(t, http.StatusFound, recorded.Code,
				"%s %s answered a redirect to %q, so the path is not mounted",
				tool.Method, path, recorded.Header().Get("Location"))

			assert.NotContains(t, strings.ToLower(shape), "<!doctype",
				"%s %s answered markup instead of the API", tool.Method, path)

			assert.True(t,
				shape == "" || strings.HasPrefix(shape, "{") || strings.HasPrefix(shape, "["),
				"%s %s must answer JSON; got %s", tool.Method, path, shape)
		})
	}
}

// mcpTestBody is a body the tool will accept, or "" for a tool that sends none.
//
// The URLs point at a closed loopback port on purpose: the reader is mounted
// here WITHOUT a discovery or content fetcher, so these answer their documented
// 503 — hermetically, with no network, and still through the real handler.
func mcpTestBody(tool mcptools.Tool) string {
	if tool.Body == nil {
		return ""
	}

	switch tool.Name {
	case "miniflux_update_entries":
		return `{"entry_ids":["000000000000000"],"status":"read"}`
	case "miniflux_create_category":
		return `{"title":"From MCP"}`
	case "miniflux_discover_feeds":
		return `{"url":"http://127.0.0.1:1/"}`
	case "miniflux_subscribe_feed":
		return `{"feed_url":"http://127.0.0.1:1/feed.xml","category_id":"000000000000000"}`
	default:
		return `{}`
	}
}

// TestMCPTools_DeclarationsAreWellFormed pins the invariants the MCP service
// enforces at startup, so a mistake fails here with a message that names the
// tool rather than as a fatal error at boot.
func TestMCPTools_DeclarationsAreWellFormed(t *testing.T) {
	tools := MCPTools("")
	require.NotEmpty(t, tools)

	snakeCase := regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	seen := make(map[string]bool, len(tools))

	for _, tool := range tools {
		t.Run(tool.Name, func(t *testing.T) {
			assert.Regexp(t, snakeCase, tool.Name, "a tool name must be snake_case")
			assert.False(t, seen[tool.Name], "tool names must be unique across the catalog")
			seen[tool.Name] = true

			assert.NotEmpty(t, tool.Description, "an agent reads the description before calling")
			assert.Contains(t, tool.Path, "/v1/", "the reader's tools call its REST API, not its HTML pages")

			// Every `{placeholder}` needs a matching path parameter, or the
			// request cannot be built.
			placeholders := regexp.MustCompile(`\{([^}]+)\}`).FindAllStringSubmatch(tool.Path, -1)
			declared := map[string]bool{}
			for _, parameter := range tool.Parameters {
				if parameter.In == "path" {
					declared[parameter.Name] = true
					assert.True(t, parameter.Required, "a path parameter is always required")
				}
			}

			for _, placeholder := range placeholders {
				assert.True(t, declared[placeholder[1]],
					"the path names {%s} but declares no such path parameter", placeholder[1])
			}
			assert.Len(t, declared, len(placeholders),
				"a declared path parameter that the path does not use is a dead argument")
		})
	}
}
