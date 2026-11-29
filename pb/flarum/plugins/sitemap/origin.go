package sitemap

import (
	"net/url"
	"os"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// instanceURLEnv is the deployment's declared canonical URL.
//
// It is the same variable the mail templates use (`RIFF_INSTANCE_URL`), and it
// wins over the request when it is set: a sitemap is content search engines
// keep for a long time, so an operator who has declared the canonical origin
// should not get a document full of whatever hostname happened to warm the
// cache (a health check on `127.0.0.1`, an internal service name).
const instanceURLEnv = "RIFF_INSTANCE_URL"

// originOf returns the absolute origin the sitemap's URLs are built on.
//
// The declared instance URL wins (scheme + host only: it may carry the Memos
// SPA's own sub-path, and the forum is a sibling of that, not a child). Without
// one, the request's own origin is used — which is exactly what a crawler
// reached, and therefore the only origin that is certainly right.
func originOf(e *core.RequestEvent) string {
	if declared := strings.TrimSpace(os.Getenv(instanceURLEnv)); declared != "" {
		if parsed, err := url.Parse(declared); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host
		}
	}

	if e == nil || e.Request == nil {
		return ""
	}

	scheme := strings.TrimSpace(e.Request.Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		scheme = strings.TrimSpace(e.Request.Header.Get("X-Forwarded-Protocol"))
	}
	if scheme == "" {
		if e.Request.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}

	host := strings.TrimSpace(e.Request.Header.Get("Host"))
	if host == "" {
		host = e.Request.Host
	}
	if host == "" {
		return ""
	}

	return scheme + "://" + host
}

// siteOf returns where this build is published.
//
// The base path is derived from the route the request hit rather than assumed:
// the module may be mounted anywhere (`RIFF_FORUM_BASE_PATH`), and every route
// this plugin serves ends with a suffix it knows, so the remainder is the mount
// path. `suffix` is that ending, e.g. "/sitemap.xml".
func siteOf(e *core.RequestEvent, suffix string) site {
	path := ""
	if e != nil && e.Request != nil {
		path = e.Request.URL.Path
	}

	basePath := strings.TrimSuffix(path, suffix)
	basePath = strings.TrimSuffix(basePath, "/")

	return site{origin: originOf(e), basePath: basePath}
}
