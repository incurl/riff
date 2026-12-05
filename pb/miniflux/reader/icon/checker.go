// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package icon

import (
	"net/url"
	"time"

	"log/slog"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/proxyrotator"
	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
)

type iconChecker struct {
	store Store
	feed  *model.Feed
	opts  Options
}

// Options are the instance settings the icon fetches read.
//
// They are a value rather than a read of a global for the same reason as the
// fetcher's: they live in the instance database and an operator can change
// them, so a global captured at boot would keep enforcing a body ceiling the
// operator had since raised.
type Options struct {
	HTTPClientUserAgent   string
	HTTPClientTimeout     time.Duration
	HTTPClientMaxBodySize int64
	HTTPClientProxyURL    *url.URL
	// AllowPrivateNetworks is the same SSRF guard the feed fetch applies. A
	// feed's ICON URL comes from the feed document, so it is attacker-supplied
	// in exactly the same way the feed URL is.
	AllowPrivateNetworks bool
}

//nolint:revive // unexported-return: the checker is an internal detail; the caller uses its methods.
func NewIconChecker(store Store, opts Options, feed *model.Feed) *iconChecker {
	return &iconChecker{
		store: store,
		feed:  feed,
		opts:  opts,
	}
}

func (c *iconChecker) UpdateOrCreateFeedIcon() {
	requestBuilder := fetcher.NewRequestBuilder().
		WithUserAgent(c.feed.UserAgent, c.opts.HTTPClientUserAgent).
		WithCookie(c.feed.Cookie, c.feed.FeedURL).
		WithTimeout(c.opts.HTTPClientTimeout).
		WithProxyRotator(proxyrotator.ProxyRotatorInstance).
		WithCustomFeedProxyURL(c.feed.ProxyURL).
		WithCustomApplicationProxyURL(c.opts.HTTPClientProxyURL).
		UseCustomApplicationProxyURL(c.feed.FetchViaProxy).
		IgnoreTLSErrors(c.feed.AllowSelfSignedCertificates).
		DisableHTTP2(c.feed.DisableHTTP2)

	iconFinder := newIconFinder(requestBuilder, c.opts, c.feed.SiteURL, c.feed.IconURL)
	if icon, err := iconFinder.findIcon(); err != nil {
		slog.Debug("Unable to find feed icon",
			slog.String("feed_id", c.feed.ID),
			slog.String("website_url", c.feed.SiteURL),
			slog.String("feed_icon_url", c.feed.IconURL),
			slog.Any("error", err),
		)
	} else if icon == nil {
		slog.Debug("No icon found",
			slog.String("feed_id", c.feed.ID),
			slog.String("website_url", c.feed.SiteURL),
			slog.String("feed_icon_url", c.feed.IconURL),
		)
	} else {
		if err := c.store.StoreFeedIcon(c.feed.UserID, c.feed.ID, icon); err != nil {
			slog.Error("Unable to store feed icon",
				slog.String("feed_id", c.feed.ID),
				slog.String("website_url", c.feed.SiteURL),
				slog.String("feed_icon_url", c.feed.IconURL),
				slog.Any("error", err),
			)
		} else {
			slog.Debug("Feed icon stored",
				slog.String("feed_id", c.feed.ID),
				slog.String("website_url", c.feed.SiteURL),
				slog.String("feed_icon_url", c.feed.IconURL),
				slog.String("icon_id", icon.ID),
				slog.String("icon_hash", icon.Hash),
			)
		}
	}
}

func (c *iconChecker) CreateFeedIconIfMissing() {
	if c.store.HasFeedIcon(c.feed.ID) {
		slog.Debug("Feed icon already exists",
			slog.String("feed_id", c.feed.ID),
		)
		return
	}

	c.UpdateOrCreateFeedIcon()
}
