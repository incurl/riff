// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package handler

import (
	"net/url"
	"time"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/icon"
	"github.com/incurl/riff/pb/miniflux/reader/processor"
)

// Options are the instance settings the refresh path reads.
//
// Upstream reads each of these from the package-level `config.Opts` global. The
// port carries them in one value the caller passes down, because they live in
// the instance database and an operator can change them: a global captured at
// boot would keep polling on a scheduler interval the operator had since
// changed, and would keep enforcing a body ceiling they had raised.
type Options struct {
	// The polling scheduler and its bounds, which decide when a feed is next
	// polled. See model.Feed.ScheduleNextCheck for the rule.
	Polling model.PollingOptions

	// The HTTP client's settings.
	HTTPClientUserAgent   string
	HTTPClientTimeout     time.Duration
	HTTPClientMaxBodySize int64
	HTTPClientProxyURL    *url.URL

	// AllowPrivateNetworks and AllowPrivateFeedProxy are the SSRF guards.
	// Both default FALSE, which is the point: a feed URL is attacker-supplied,
	// so an unguarded fetch lets a reader make the instance read the cloud
	// instance's credentials at 169.254.169.254.
	AllowPrivateNetworks  bool
	AllowPrivateFeedProxy bool

	// The sanitizer's settings, applied to every entry this refresh stores.
	Sanitizer SanitizerOptions

	// RSSBridgeEnabled gates the discovery step that asks an RSS-Bridge instance
	// for a feed. URL and Token are only meaningful when it is on.
	//
	// It lives here rather than in the job worker because DISCOVERY is where it is
	// used: a refresh never calls a bridge, and the REST API's `POST /v1/discover`
	// and the reader's own subscribe form both come through FindSubscriptions.
	RSSBridgeEnabled bool
	RSSBridgeURL     string
	RSSBridgeToken   string
}

// Processor returns the processor's settings, derived from this one value.
//
// The handler holds ONE Options and derives the per-package shapes from it, so
// a caller cannot pass a fetcher timeout that disagrees with the processor's.
func (o Options) Processor() processor.Options {
	return processor.Options{
		HTTPClientTimeout:     o.HTTPClientTimeout,
		HTTPClientMaxBodySize: o.HTTPClientMaxBodySize,
		HTTPClientUserAgent:   o.HTTPClientUserAgent,
		HTTPClientProxyURL:    o.HTTPClientProxyURL,
		AllowPrivateNetworks:  o.AllowPrivateNetworks,
	}
}

// Icon returns the icon checker's settings.
func (o Options) Icon() icon.Options {
	return icon.Options{
		HTTPClientUserAgent:   o.HTTPClientUserAgent,
		HTTPClientTimeout:     o.HTTPClientTimeout,
		HTTPClientMaxBodySize: o.HTTPClientMaxBodySize,
		HTTPClientProxyURL:    o.HTTPClientProxyURL,
		AllowPrivateNetworks:  o.AllowPrivateNetworks,
	}
}

// SanitizerOptions are the sanitizer's operator settings.
type SanitizerOptions struct {
	YouTubeEmbedDomain      string
	InvidiousInstance       string
	YouTubeEmbedURLOverride string
}

// Store is the slice of the data layer the refresh path needs.
//
// Upstream passes its concrete `*storage.Storage`. An interface keeps this
// package BELOW pb/miniflux — it must not import the store, or the reader
// would depend on the module that depends on the reader — and it lets a test
// drive the whole refresh without a database.
type Store interface {
	// UserByID returns a reader's preferences.
	UserByID(userID string) (*model.User, error)
	// FeedByID returns one of a user's feeds.
	FeedByID(userID, feedID string) (*model.Feed, error)
	// CategoryIDExists reports whether the category belongs to the user, which
	// is what stops a reader creating a feed in somebody else's category.
	CategoryIDExists(userID, categoryID string) (bool, error)
	// FeedURLExists reports whether the user already subscribes to this URL.
	FeedURLExists(userID, feedURL string) bool
	// AnotherFeedURLExists reports whether a DIFFERENT feed of this user
	// already has this URL — which is how a redirect to an already-subscribed
	// feed is caught, and why a feed that 301s cannot end up stored twice.
	AnotherFeedURLExists(userID, feedID, feedURL string) bool
	// WeeklyFeedEntryCount counts a feed's entries from the last seven days,
	// which only the entry-frequency scheduler uses.
	WeeklyFeedEntryCount(userID, feedID string) (int, error)
	// CreateFeed inserts a feed.
	CreateFeed(feed *model.Feed) error
	// UpdateFeed saves a feed's changed fields.
	UpdateFeed(feed *model.Feed) error
	// UpdateFeedError saves ONLY the failure state, so a refresh that failed
	// does not clobber the rest of the row with a stale in-memory copy.
	UpdateFeedError(feed *model.Feed) error
	// RefreshFeedEntries writes a refresh's entries, returning the ones that
	// were actually NEW — which is what an integration push consumes.
	RefreshFeedEntries(userID, feedID string, entries model.Entries, updateExistingEntries bool) (model.Entries, error)
	// StoreFeedIcon points a feed at an icon, creating the icon row when the
	// content hash is new.
	StoreFeedIcon(userID, feedID string, icon *model.Icon) error
	// HasFeedIcon reports whether a feed already has an icon.
	HasFeedIcon(feedID string) bool
	// GetReadTime returns an already-stored entry's reading time, so an
	// existing entry is not re-fetched for a watch time.
	//
	// It is here because the handler passes this Store straight to the
	// processor, which needs it; the handler itself never calls it.
	GetReadTime(feedID, hash string) int
	// IsNewEntry reports whether a parsed entry is one the feed does not hold
	// yet AND that the reader has not deleted.
	//
	// Also the processor's, for the same reason: the handler passes this Store
	// through. The tombstone half matters — without it a deleted entry would
	// be re-scraped on every refresh.
	IsNewEntry(feedID, hash string) (bool, error)
}
