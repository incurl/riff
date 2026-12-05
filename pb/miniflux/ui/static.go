package ui

import (
	"strings"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"

	"github.com/incurl/riff/pb/miniflux/ui/static"
)

// The static assets: the CSS bundles, the JavaScript bundles, the icons and the
// web manifest.
//
// # Why the checksum is in the path
//
// Every URL carries a checksum of the asset's OWN bytes, so a rebuilt bundle has
// a new URL. Without it the browser (and any CDN in front of the instance) keeps
// the previous CSS after a deploy, and a fix looks like it did not ship. The
// checksum is compared against the bundle's, so a request for a stale one is a
// 404 rather than a wrong-asset-served-as-cacheable.
//
// The URL shapes are upstream's, because the templates and the bundled
// JavaScript emit them:
//
//	/stylesheets/{checksum}/{theme}.css
//	/js/{checksum}/app.js
//	/js/{checksum}/service-worker.js
//	/icon/{checksum}/{filename}
//	/favicon.ico
//	/manifest.json

// mountStatic registers the asset routes beneath the prefix.
func (s *Server) mountStatic(r *router.Router[*core.RequestEvent]) {
	prefix := s.opts.BasePath

	r.GET(prefix+"/stylesheets/{checksum}/{filename}", s.stylesheetHandler)
	r.GET(prefix+"/js/{checksum}/{filename}", s.javascriptHandler)
	r.GET(prefix+"/icon/{checksum}/{filename}", s.binaryHandler)
	r.GET(prefix+"/favicon.ico", s.faviconHandler)
	r.GET(prefix+"/manifest.json", s.manifestHandler)
}

// serveBundle writes a bundled asset with its cache headers.
//
// `immutable` is correct here and nowhere else in this module: the URL contains
// the content's checksum, so the bytes behind a given URL can never change.
func serveBundle(e *core.RequestEvent, checksum, wantChecksum, contentType string, data []byte) error {
	if checksum != wantChecksum {
		// A stale checksum is a stale URL — the asset WAS replaced. Answering
		// with the new bytes under the old URL would cache the new asset for a
		// year against a URL that promises the old one.
		return e.NotFoundError("asset not found", nil)
	}

	e.Response.Header().Set("Content-Type", contentType)
	e.Response.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, err := e.Response.Write(data)
	return err
}

// stylesheetHandler serves a CSS bundle.
func (*Server) stylesheetHandler(e *core.RequestEvent) error {
	filename := e.Request.PathValue("filename")
	bundle, found := static.StylesheetBundles[filename]
	if !found {
		return e.NotFoundError("stylesheet not found", nil)
	}
	return serveBundle(e, e.Request.PathValue("checksum"), bundle.Checksum,
		"text/css; charset=utf-8", bundle.Data)
}

// javascriptHandler serves a JavaScript bundle.
func (s *Server) javascriptHandler(e *core.RequestEvent) error {
	filename := e.Request.PathValue("filename")
	bundle, found := static.JavascriptBundles[filename]
	if !found {
		return e.NotFoundError("script not found", nil)
	}

	// # The service worker needs its scope GRANTED, not just requested
	//
	// A worker may only control requests under its scope, and the default scope is
	// the directory it was served from — here `/flux/js/<checksum>/`, which covers no
	// page at all. The registration asks for the reader's base path instead, and the
	// browser REFUSES that with a SecurityError unless this header allows it. Without
	// the header the worker never registers, so nothing is cached and the offline
	// page never appears — all silently, because the registration's `.catch` only
	// logs.
	if filename == "service-worker.js" {
		e.Response.Header().Set("Service-Worker-Allowed", s.routePath("/"))
	}

	return serveBundle(e, e.Request.PathValue("checksum"), bundle.Checksum,
		"text/javascript; charset=utf-8", bundle.Data)
}

// binaryHandler serves an icon or another binary asset from the bundle.
func (*Server) binaryHandler(e *core.RequestEvent) error {
	filename := e.Request.PathValue("filename")
	bundle, found := static.BinaryBundles[filename]
	if !found {
		return e.NotFoundError("icon not found", nil)
	}

	contentType := "application/octet-stream"
	//nolint:revive // enforce-switch-style: the default IS the fallback declared
	// above, so an unrecognised extension is already handled.
	switch {
	case strings.HasSuffix(filename, ".svg"):
		contentType = "image/svg+xml"
	case strings.HasSuffix(filename, ".png"):
		contentType = "image/png"
	case strings.HasSuffix(filename, ".ico"):
		contentType = "image/x-icon"
	}

	return serveBundle(e, e.Request.PathValue("checksum"), bundle.Checksum, contentType, bundle.Data)
}

// faviconHandler serves the favicon.
//
// Browsers ask for `/favicon.ico` on their own, before any page markup is read,
// so this route must exist or the request falls through to the SPA catch-all and
// answers a page as an image.
func (*Server) faviconHandler(e *core.RequestEvent) error {
	bundle, found := static.BinaryBundles["favicon.ico"]
	if !found {
		return e.NotFoundError("favicon not found", nil)
	}
	e.Response.Header().Set("Content-Type", "image/x-icon")
	e.Response.Header().Set("Cache-Control", "public, max-age=86400")
	_, err := e.Response.Write(bundle.Data)
	return err
}

// manifestHandler serves the web app manifest.
//
// The manifest's own URLs are rewritten to the mount prefix: a manifest is
// fetched once and then used to launch the app, so an `icon-192.png` written
// relative would resolve against `/` on the sub-path layouts and 404.
func (s *Server) manifestHandler(e *core.RequestEvent) error {
	if bundle, found := static.BinaryBundles["manifest.json"]; found {
		e.Response.Header().Set("Content-Type", "application/manifest+json")
		_, err := e.Response.Write(bundle.Data)
		return err
	}

	// No bundled manifest: serve a minimal one rather than a 404, because the
	// layout always emits the <link rel="manifest"> and a 404 there is a console
	// error on every page load.
	body := `{"name":"Miniflux","short_name":"Miniflux","start_url":"` + s.opts.BasePath + `/unread","display":"standalone"}`
	e.Response.Header().Set("Content-Type", "application/manifest+json")
	_, err := e.Response.Write([]byte(body))
	return err
}
