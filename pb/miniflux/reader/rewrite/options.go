// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package rewrite

import "sync"

// Options are the instance settings the rewrite rules read.
//
// Upstream reads them from the package-level `config.Opts` global. The port
// keeps them package-level too, but as an explicit value behind a setter
// rather than an environment-variable parser's output, because the settings
// live in the instance database and an operator can change them at runtime.
//
// The shape is a package-level value because upstream's rule table is a map of
// `func(entryURL, entryContent string) string`, and threading an options
// parameter through every one of those signatures would change the table's
// type — a far more invasive edit than the setting it carries, and one that
// would make the ported rules harder to compare against upstream's.
//
// The zero value is upstream's behaviour with no operator configuration: the
// YouTube player rules are simply inert, because an empty override would build
// an iframe with no host.
type Options struct {
	// YouTubeEmbedURLOverride is the base URL a YouTube video id is appended to
	// when a rule adds a player. Upstream's default is
	// `https://www.youtube-nocookie.com/embed/`.
	YouTubeEmbedURLOverride string
	// InvidiousInstance is the host the `add_youtube_video_using_invidious_player`
	// rule plays through. Upstream's default is `yewtu.be`.
	InvidiousInstance string
}

// DefaultOptions returns upstream's installed defaults.
func DefaultOptions() Options {
	return Options{
		YouTubeEmbedURLOverride: "https://www.youtube-nocookie.com/embed/",
		InvidiousInstance:       "yewtu.be",
	}
}

var (
	optionsMu sync.RWMutex
	options   = DefaultOptions()
)

// SetOptions installs the instance's rewrite settings.
//
// It is called from the module's registration, after the settings row is read,
// and again whenever an operator saves the settings. It is safe to call
// concurrently with a refresh that is already applying rules.
func SetOptions(value Options) {
	optionsMu.Lock()
	options = value
	optionsMu.Unlock()
}

// CurrentOptions returns the installed settings.
func CurrentOptions() Options {
	optionsMu.RLock()
	defer optionsMu.RUnlock()
	return options
}
