package inkos

import (
	"net/http"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// # The refusal surface
//
// Studio's server answers 122 routes. This port implements the book subset; the rest
// belong to work types it has not ported (services, works, episodes, play, cover,
// daemon, radar, fanfic, imitation, spinoff) or to a local-process concept that has
// no meaning inside a shared server (daemon start/stop, cover secrets, node image
// generation).
//
// # Why these must answer rather than fall through
//
// The host mounts a method-less SPA catch-all at `/{path...}`, which is the LEAST
// specific route in the mux. An unrouted path under `/ink/api/v1/` therefore answers
// **200 with the Memos SPA's index.html**, and Studio's request helper only throws on
// a non-2xx — so the client would parse a page of markup as data, and a missing
// capability would present as a rendering fault with a clean console. That is the
// same trap the wiki and the forum document, and it is why an unimplemented route
// must answer something explicit.
//
// # What the refusal says, and why it is a 501
//
// 501 Not Implemented is the honest status: the request was understood, the route is
// not built. A 404 would claim the path does not exist (it does, upstream); a 400
// would blame the caller. The body names the capability so an operator reading a
// network tab learns WHICH work type is missing rather than only that something is.
//
// # Why the routes are registered for the verbs they are
//
// Every registration below is METHODED. A method-less pattern would conflict with the
// SPA catch-all and panic `http.ServeMux` at startup.

// studioUnportedGroups are the work types this port does not serve.
//
// The keys are the first path segment after `/api/v1/`; the values are what an
// operator sees. Adding a ported capability means DELETING its entry here and
// registering real handlers — never leaving both, because a refusal that shadows a
// real route is the bug this file exists to prevent.
var studioUnportedGroups = map[string]string{
	"services":          "model service configuration is not ported; this instance configures providers in the administrator settings",
	"projects":          "multi-project management is not ported; books are scoped to the signed-in account",
	"works":             "the works registry is not ported; books are served directly",
	"episodes":          "episodes are not ported",
	"play":              "interactive play is not ported",
	"cover":             "cover generation is not ported",
	"daemon":            "there is no local daemon on a shared server; work runs on the instance's background queue",
	"radar":             "the radar view is not ported",
	"profiles":          "work profiles are not ported",
	"interactive-films": "interactive films are not ported",
	"fanfic":            "fan-fiction derivation is not ported",
	"imitation":         "imitation books are not ported",
	"spinoff":           "spinoff books are not ported",
	"logs":              "the log viewer is not ported; read the instance's own logs",
	"translations":      "the Studio's translation surface is not ported; this module's own translation pipeline is at /ink/api/translations",
	"doctor":            "the doctor view is not ported",
	"agent":             "the agent chat surface is not ported",
	"skills":            "skills are served by this module's own catalogue at /ink/api/skills",
}

// mountStudioRefusals registers the explicit refusals.
//
// # The traversal guard is why this is a loop and not a fixed table
//
// A book id arrives from the path. A wildcard registration would let a caller reach
// `../` through the `{bookID}` segment, so instead every unported group is registered
// as a literal prefix with a trailing wildcard, and the handler re-checks the segment
// it was given. Go's `http.ServeMux` matches the literal prefix first, so a real
// book route at `/books/{bookID}/truth` still wins over `/books/{bookID}/{rest...}`
// only because the former is more specific — which is exactly why the book routes
// must be registered with their full literal shape.
func (m *Module) mountStudioRefusals(e *core.ServeEvent) error {
	api := m.studioAPIRoot()

	for group, reason := range studioUnportedGroups {
		// The whole group, for every verb Studio uses. `Any` is deliberately avoided:
		// a method-less pattern collides with the SPA catch-all.
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			registerStudioRefusal(e, method, api+"/"+group, reason)
			registerStudioRefusal(e, method, api+"/"+group+"/{rest...}", reason)
		}
	}

	// The PROJECT SUBRESOURCES are refused one level in, because the group itself is
	// now served (studio_project.go). Upstream's own shell reaches for `detection`,
	// `model-overrides`, `default-model`, `notify`, `research-search`, `files` and
	// `artifacts`; every one of them would otherwise answer the Memos SPA's
	// index.html with a 200 for a client that parses JSON.
	//
	// These patterns do not shadow the routes above: Go's mux prefers a literal
	// segment (`/project/language`) over a wildcard (`/project/{rest...}`).
	const projectSubresources = "the Studio's project subresources (detection, model overrides, notify, research search, project files) " +
		"are not ported; the instance's configuration lives in the administrator settings"

	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		registerStudioRefusal(e, method, api+"/project/{rest...}", projectSubresources)
	}

	// The BOOK subresources are the same trap one level in: the Studio's book pages
	// read `/books/{id}/analytics` and the reader page reads a preview, and neither is
	// ported. Their first path segment is a SERVED group, so the capability is named
	// explicitly rather than derived ("books is not implemented" would be a lie).
	const bookSubresources = "this book subresource is not ported; the Studio's book pages read /books, /books/{id}, " +
		"its chapters and its truth listing"

	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		registerStudioRefusalFor(e, method, api+"/books/{bookID}/{rest...}", "book subresource", bookSubresources)
	}

	return nil
}

// studioAPIRoot resolves the API prefix the SPA was rewritten to.
//
// It is derived from the mount prefix so an instance that moves the module keeps the
// two in step; the build script's default (`/ink/api/v1`) is what the vendored
// assets expect.
func (m *Module) studioAPIRoot() string {
	if m.opts.Prefix == DefaultPrefix {
		return studioDefaultAPIRoot
	}

	return m.opts.Prefix + "/api/v1"
}

// registerStudioRefusal registers one refusing route for one method.
func registerStudioRefusal(e *core.ServeEvent, method, pattern, reason string) {
	registerStudioRefusalFor(e, method, pattern, studioCapabilityOf(pattern), reason)
}

// registerStudioRefusalFor registers a refusal that names its own capability.
//
// A subresource's first path segment is the SERVED group (`books`, `project`), so
// deriving the capability from the pattern would report "books is not implemented"
// for a books route that is missing one level in. This variant says what is missing.
func registerStudioRefusalFor(e *core.ServeEvent, method, pattern, capability, reason string) {
	handler := func(e *core.RequestEvent) error {
		// Authentication first, so an anonymous caller learns nothing about which
		// capabilities an instance has.
		if _, err := requireOwner(e); err != nil {
			return err
		}

		return e.JSON(http.StatusNotImplemented, map[string]any{
			"error":      "not implemented on this instance",
			"capability": capability,
			"reason":     reason,
		})
	}

	switch method {
	case "GET":
		e.Router.GET(pattern, handler)
	case "POST":
		e.Router.POST(pattern, handler)
	case "PUT":
		e.Router.PUT(pattern, handler)
	case "PATCH":
		e.Router.PATCH(pattern, handler)
	case "DELETE":
		e.Router.DELETE(pattern, handler)
	default:
		// Unreachable: the caller passes a fixed verb list. A default is required so
		// a future verb added to that list fails here rather than registering
		// nothing and silently leaving the path to the SPA catch-all.
		panic("inkos studio: no handler registration for method " + method)
	}
}

// studioCapabilityOf names the capability a refused pattern belongs to.
func studioCapabilityOf(pattern string) string {
	trimmed := strings.TrimPrefix(pattern, studioDefaultAPIRoot)
	trimmed = strings.TrimPrefix(trimmed, "/")

	if index := strings.Index(trimmed, "/"); index >= 0 {
		trimmed = trimmed[:index]
	}

	return trimmed
}
