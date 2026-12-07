package inkos

import (
	"io/fs"
	"mime"
	"net/url"
	"path"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// studioMountRoot is where the SPA is served, relative to the module prefix.
const studioMountRoot = "/studio"

// mountStudioSPA registers the front end's own routes.
//
// # Why the routes are methoded and the shell is NOT a catch-all
//
// A method-less `GET /ink/studio/{path...}` would be a subtree pattern competing
// with the host's own method-less SPA catch-all, and `http.ServeMux` panics on the
// pair. Registering the assets as a methoded GET keeps them strictly more specific,
// which is how the wiki and the forum coexist with the Memos SPA.
//
// # The asset route is a wildcard, and the shell is an exact path
//
// The shell answers exactly `/ink/studio` and `/ink/studio/`; the assets answer the
// subtree beneath. A caller who asks for a path that is neither gets the shell, so a
// deep link (Studio uses HASH routing, so it does not make them, but a stale
// bookmark might) still boots the application.
func (m *Module) mountStudioSPA(e *core.ServeEvent) error {
	assets, err := loadStudioAssets()
	if err != nil {
		return err
	}

	root := m.opts.Prefix + studioMountRoot

	e.Router.GET(root, func(e *core.RequestEvent) error { return serveStudioShell(e, assets) })
	e.Router.GET(root+"/", func(e *core.RequestEvent) error { return serveStudioShell(e, assets) })
	e.Router.GET(root+"/assets/{file...}", func(e *core.RequestEvent) error {
		// The route pattern already carries `assets/`, so the wildcard is the name
		// INSIDE that directory. Prepending it again here made every asset a 404 —
		// a defect no unit test caught, because the fallback shell served happily.
		return serveStudioAsset(e, assets, "assets/"+pathParam(e, "file"))
	})

	return nil
}

// serveStudioShell answers with the SPA's index.html.
func serveStudioShell(e *core.RequestEvent, assets *studioAssets) error {
	if !assets.hasBuild() {
		e.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, err := e.Response.Write(assets.fallback)

		return err
	}

	index, err := fs.ReadFile(assets.dist, "index.html")
	if err != nil {
		return e.InternalServerError("could not read the Studio shell", err)
	}

	// The shell mints no content-hashed URLs of its own beyond the asset names it
	// already carries, but it is still the entry point: a cached copy is a copy that
	// can reference assets a redeploy has replaced.
	e.Response.Header().Set("Content-Type", "text/html; charset=utf-8")
	e.Response.Header().Set("Cache-Control", "max-age=0, no-store")
	_, writeErr := e.Response.Write(index)

	return writeErr
}

// serveStudioAsset answers one file from the built asset tree.
func serveStudioAsset(e *core.RequestEvent, assets *studioAssets, name string) error {
	if !assets.hasBuild() {
		return e.NotFoundError("Studio is not built into this binary", nil)
	}

	// # The guard, stated precisely
	//
	// Two checks, and it is worth being exact about what each one is for, because
	// the obvious reading of "ValidPath stops traversal" is wrong for this input.
	//
	// Go's mux hands a wildcard over still PERCENT-ENCODED, so `..%2findex.html`
	// arrives as that literal string — which contains no `..` ELEMENT, and
	// `fs.ValidPath` therefore returns TRUE for it. Decoding first is what turns the
	// check into one that sees the real `..` and refuses it.
	//
	// What actually keeps a read inside the tree is `embed.FS` itself: it rejects a
	// name that is not a literal path in the embedded set, so a name that somehow
	// slipped past both checks would still fail to open. The checks above are
	// therefore defence in depth — they make the refusal explicit and early, and
	// they are what a future change to a different filesystem (an `os.DirFS`, say,
	// whose behaviour on such a name is the operating system's) would rely on.
	decoded, decodeErr := url.PathUnescape(strings.TrimSpace(name))
	if decodeErr != nil {
		return e.NotFoundError("that asset does not exist", decodeErr)
	}

	if !fs.ValidPath(decoded) {
		return e.NotFoundError("that asset does not exist", nil)
	}

	cleaned := decoded

	content, err := fs.ReadFile(assets.dist, cleaned)
	if err != nil {
		return e.NotFoundError("that asset does not exist", err)
	}

	contentType := mime.TypeByExtension(path.Ext(cleaned))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	// Vite content-hashes every asset name, so an asset URL is immutable: a redeploy
	// produces a new name rather than new bytes behind the old one.
	e.Response.Header().Set("Content-Type", contentType)
	e.Response.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, writeErr := e.Response.Write(content)

	return writeErr
}
