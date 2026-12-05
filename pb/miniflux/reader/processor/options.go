// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package processor

import (
	"net/url"
	"time"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Options are the instance settings the processor reads.
//
// Upstream reads each of these from the package-level `config.Opts` global,
// deep inside the pipeline — the timeout from the request builder, the body
// ceiling from the scraper, the watch-time switches from the platform helpers.
// The port carries them in one value the caller passes down, because they live
// in the instance database and an operator can change them: a global captured
// at boot would keep enforcing a body ceiling the operator had since raised.
//
// The zero value is deliberately conservative: no watch-time fetching, a 20
// second timeout and a 10 MiB body ceiling, which is upstream's installed
// default.
type Options struct {
	// HTTPClientTimeout bounds one request.
	HTTPClientTimeout time.Duration
	// HTTPClientMaxBodySize bounds a fetched document. The page fetched for
	// content extraction is attacker-controlled, so this is the ceiling that
	// keeps a huge response from being buffered in memory.
	HTTPClientMaxBodySize int64
	// HTTPClientUserAgent is the default User-Agent, used when a feed does not
	// set its own.
	HTTPClientUserAgent string
	// HTTPClientProxyURL is the instance-wide proxy.
	HTTPClientProxyURL *url.URL

	// The four watch-time switches. Each one costs an extra HTTP request per
	// matching entry, so upstream ships them all OFF.
	FetchYouTubeWatchTime  bool
	FetchNebulaWatchTime   bool
	FetchOdyseeWatchTime   bool
	FetchBilibiliWatchTime bool
	// YouTubeAPIKey, when set, makes the YouTube watch time come from the API
	// in one batched request instead of one page fetch per entry.
	YouTubeAPIKey string

	// AllowPrivateNetworks lets the watch-time requests reach a private or
	// reserved address. It is FALSE by default and is the same SSRF guard the
	// fetcher applies: a watch-time URL is derived from an attacker-supplied
	// entry URL, so an unguarded fetch is the same exposure as an unguarded
	// feed fetch. A test sets it because its server listens on loopback.
	AllowPrivateNetworks bool
}

// DefaultOptions returns upstream's installed defaults.
func DefaultOptions() Options {
	return Options{
		HTTPClientTimeout:      20 * time.Second,
		HTTPClientMaxBodySize:  10 * 1024 * 1024,
		HTTPClientUserAgent:    "Mozilla/5.0 (compatible; Miniflux; +https://miniflux.app)",
		FetchYouTubeWatchTime:  false,
		FetchNebulaWatchTime:   false,
		FetchOdyseeWatchTime:   false,
		FetchBilibiliWatchTime: false,
	}
}

// Store is the narrow slice of the data layer the processor needs.
//
// Upstream passes its concrete `*storage.Storage` and calls three methods on
// it. An interface here keeps the processor BELOW pb/miniflux — it must not
// import the store, or the reader would depend on the module that depends on
// the reader — and it makes the pipeline testable without a database.
//
// A nil Store is valid: every method is a no-op returning the zero value, so a
// test that only exercises the filter and sanitize stages needs none.
type Store interface {
	// UserByID returns a reader's preferences.
	UserByID(userID string) (*model.User, error)
	// IsNewEntry reports whether a parsed entry is one the feed does not hold
	// yet AND that the reader has not deleted. The tombstone half matters:
	// without it a deleted entry would be re-scraped on every refresh.
	IsNewEntry(feedID, hash string) (bool, error)
	// GetReadTime returns an already-stored entry's reading time, so an
	// existing entry is not re-fetched for a watch time.
	GetReadTime(feedID, hash string) int
}
