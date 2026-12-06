package inkos

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/mcptools"
)

// TestMCPTools_PathsAreRouted pins the contract the catalog relies on: every path a
// declared tool names is a route the module serves.
//
// # Why the assertion is on the SHAPE
//
// An unrouted path under `/ink/` is not a 404 — in the real binary the Memos SPA's
// catch-all answers it with `index.html` and a 200, and the MCP adapter would parse
// markup as JSON. So the test reads for markup and for a redirect, and accepts any
// JSON status: a 401 from an anonymous caller is still proof the route exists.
func TestMCPTools_PathsAreRouted(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	for _, tool := range MCPTools("") {
		t.Run(tool.Name, func(t *testing.T) {
			path := tool.Path
			for _, parameter := range tool.Parameters {
				if parameter.In == "path" {
					// The id does not have to exist: a routed path answers a JSON
					// 401/404, which is what the assertions read.
					path = strings.ReplaceAll(path, "{"+parameter.Name+"}", "000000000000000")
				}
			}

			body := ""
			if tool.Body != nil {
				body = `{}`
			}

			recorder := call(t, mux, tool.Method, path, "", body)
			shape := strings.ToLower(strings.TrimSpace(recorder.Body.String()))

			assert.NotEqual(t, http.StatusFound, recorder.Code,
				"%s %s answered a redirect to %q, so the path is not mounted",
				tool.Method, path, recorder.Header().Get("Location"))

			assert.NotContains(t, shape, "<!doctype",
				"%s %s answered markup instead of the API", tool.Method, path)

			assert.True(t,
				shape == "" || strings.HasPrefix(shape, "{") || strings.HasPrefix(shape, "["),
				"%s %s must answer JSON; got %s", tool.Method, path, shape)
		})
	}
}

// TestMCPTools_DeclarationsAreWellFormed pins the invariants the MCP service enforces
// at startup, so a mistake fails here naming the tool rather than as a fatal error at
// boot.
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
			assert.True(t, strings.HasPrefix(tool.Path, "/ink/api/"),
				"the module's tools call its API: %s", tool.Path)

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
				"a declared path parameter the path does not use is a dead argument")
		})
	}
}

// TestMCPTools_ThereIsNoSnapshotWriter pins the invariant at the tool boundary.
//
// The module's whole safety story is that a book's truth changes only through a
// validated PATCH. A tool that accepted a snapshot would hand that guarantee away to
// whoever wrote the tool, which is exactly the kind of convenience that quietly
// becomes the normal path.
func TestMCPTools_ThereIsNoSnapshotWriter(t *testing.T) {
	for _, tool := range MCPTools("") {
		if tool.Method == http.MethodGet {
			continue
		}

		// Every write is either the patch endpoint, a queued chapter, a rollback or a
		// book creation — none of which accepts authoritative state wholesale.
		assert.NotEqual(t, "/ink/api/books/{bookID}/state", tool.Path,
			"%s must not write the state endpoint", tool.Name)

		if tool.Body == nil {
			continue
		}

		properties, isMap := tool.Body.Schema["properties"].(map[string]any)
		if !isMap {
			continue
		}
		for field := range properties {
			assert.NotEqual(t, "snapshot", field,
				"%s must not accept a whole snapshot", tool.Name)
			assert.NotEqual(t, "state", field,
				"%s must not accept a whole state document", tool.Name)
		}
	}
}

// TestMCPTools_ThePrefixIsHonoured pins that a moved module still declares the paths
// it actually mounts.
func TestMCPTools_ThePrefixIsHonoured(t *testing.T) {
	for _, tool := range MCPTools("/writing/") {
		assert.True(t, strings.HasPrefix(tool.Path, "/writing/api/"),
			"a moved module must declare the mounted path; got %s", tool.Path)
	}

	// And the default is applied when none is given.
	for _, tool := range MCPTools("") {
		assert.True(t, strings.HasPrefix(tool.Path, DefaultPrefix+"/api/"),
			"expected the default prefix; got %s", tool.Path)
	}
}

// mcptoolsParameter is a compile-time assertion that the declaration type is the leaf
// one the catalog consumes.
var _ []mcptools.Tool = MCPTools("")
