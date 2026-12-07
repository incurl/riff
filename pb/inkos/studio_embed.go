package inkos

import (
	"embed"
	"io/fs"

	"github.com/pkg/errors"
)

// uiFS embeds the Studio front end.
//
// It embeds the whole `studio/ui` directory rather than `studio/ui/dist`, for the reason the wiki
// documents: `.gitignore` ignores every `dist/` directory (they are build output), so
// a `//go:embed all:studio/ui/dist` would not compile in a fresh clone. The tracked
// `studio/ui/index.html` is a dependency-free fallback shell, and a real Studio build dropped
// into `ui/dist/` takes precedence over it.
//
// The `all:` prefix keeps dotfiles, which a plain pattern silently drops.
//
//go:embed all:studio/ui
var uiFS embed.FS

// studioAssets is the resolved front end: the optional Studio build plus the
// always-present fallback.
type studioAssets struct {
	// dist is the built SPA, or nil when none was copied in.
	dist fs.FS
	// fallback is ui/index.html, served when dist has no index.html.
	fallback []byte
}

// loadStudioAssets resolves the embedded front end.
func loadStudioAssets() (*studioAssets, error) {
	dist, err := fs.Sub(uiFS, "studio/ui/dist")
	if err != nil {
		// No SPA was built in; that is the default in a fresh clone, not an error.
		dist = nil
	}

	fallback, err := fs.ReadFile(uiFS, "studio/ui/index.html")
	if err != nil {
		return nil, errors.Wrap(err, "inkos studio: the fallback shell is missing")
	}

	assets := &studioAssets{dist: dist, fallback: fallback}

	if dist != nil {
		if _, statErr := fs.Stat(dist, "index.html"); statErr != nil {
			// A dist directory with no index.html is a partial build, not a usable
			// one; treat it as absent so the fallback answers instead of a 404.
			assets.dist = nil
		}
	}

	return assets, nil
}

// hasBuild reports whether a real Studio build is embedded.
func (a *studioAssets) hasBuild() bool { return a.dist != nil }
