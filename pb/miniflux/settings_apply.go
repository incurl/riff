package miniflux

import (
	"github.com/incurl/riff/pb/miniflux/reader/rewrite"
)

// applySettingsToPackages pushes the instance settings into the packages that
// keep them as package-level values.
//
// Two packages do that — `rewrite` and (through the sanitizer options) the
// content pipeline — because they read their settings from deep inside a rule
// table, whose function signatures the port keeps identical to upstream's.
// Threading a parameter through every signature would be a larger change than
// the setting it carries, so the setting is installed once per module build and
// re-installed on a save instead.
//
// The fetcher, the processor and the handler take their settings as values and
// need nothing here.
func (m *Module) applySettingsToPackages() {
	rewrite.SetOptions(rewrite.Options{
		YouTubeEmbedURLOverride: m.settings.YouTubeEmbedURLOverride,
		InvidiousInstance:       m.settings.InvidiousInstance,
	})
}
