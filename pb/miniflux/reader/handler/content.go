package handler

import (
	"github.com/incurl/riff/pb/miniflux/locale"
	"github.com/incurl/riff/pb/miniflux/reader/scraper"
	"github.com/incurl/riff/pb/miniflux/reader/subscription"
)

// Two operations that fetch OUTSIDE a refresh: subscription discovery and
// full-content extraction.
//
// Both were upstream instance methods on its handler; here they are package
// functions because they need nothing but the options and the URL, which is also
// what makes them callable from the REST API without that package owning a feed.

// FindSubscriptions resolves a URL to the feeds it names.
//
// The identity is EMPTY on purpose. Discovery runs before a feed exists (the
// reader pasted a site URL), so there is no per-feed proxy, cookie or user agent
// to apply, and the instance defaults are the correct ones. The SSRF policy comes
// from the same options as every other fetch, which is the point of sharing
// RequestBuilder rather than assembling a client here.
//
// The RSS-bridge arguments come from the instance settings, and are only passed
// when the operator turned the bridge on: an enabled bridge with a blank URL
// would otherwise be a step that runs and finds nothing.
func FindSubscriptions(opts Options, websiteURL string) (subscription.Subscriptions, *locale.LocalizedErrorWrapper) {
	finder := subscription.NewSubscriptionFinder(
		RequestBuilder(opts, FeedHTTPIdentity{}),
		opts.HTTPClientMaxBodySize,
	)

	bridgeURL, bridgeToken := "", ""
	if opts.RSSBridgeEnabled {
		bridgeURL, bridgeToken = opts.RSSBridgeURL, opts.RSSBridgeToken
	}

	return finder.FindSubscriptions(websiteURL, bridgeURL, bridgeToken)
}

// FetchContent re-extracts an article's full text from its own URL.
//
// It uses the feed's scraper rules when it has them and the built-in readability
// fallback otherwise, which is the same order a refresh takes. That is what makes
// the answer trustworthy: what the reader is shown here is what a later refresh
// would have stored.
func FetchContent(opts Options, identity FeedHTTPIdentity, pageURL, scraperRules string) (string, error) {
	_, content, err := scraper.ScrapeWebsite(
		RequestBuilder(opts, identity),
		pageURL,
		scraperRules,
		opts.HTTPClientMaxBodySize,
	)
	if err != nil {
		return "", err
	}
	return content, nil
}
