// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package processor

import (
	"log/slog"
	"net/url"
	"slices"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/proxyrotator"
	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
	"github.com/incurl/riff/pb/miniflux/reader/filter"
	"github.com/incurl/riff/pb/miniflux/reader/readingtime"
	"github.com/incurl/riff/pb/miniflux/reader/rewrite"
	"github.com/incurl/riff/pb/miniflux/reader/sanitizer"
	"github.com/incurl/riff/pb/miniflux/reader/scraper"
	"github.com/incurl/riff/pb/miniflux/reader/urlcleaner"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

// ProcessFeedEntries downloads original web page for entries and apply filters.
// ProcessFeedEntries applies the reader's and the feed's rules to a parsed
// feed: the block/keep filters, the URL rewriting, the optional full-page
// scrape, the content rewrite rules, the sanitizer and the reading time.
//
// It mutates feed.Entries in place, keeping only the entries that survive the
// filters — which is why the sanitizer always runs LAST: nothing reaches the
// caller that has not been through it, and nothing is written to
// `miniflux_entries.content` that has not been sanitized.
func ProcessFeedEntries(store Store, opts Options, feed *model.Feed, userID string, forceRefresh bool) {
	var filteredEntries model.Entries

	user, storeErr := store.UserByID(userID)
	if storeErr != nil {
		slog.Error("Database error", slog.Any("error", storeErr))
		return
	}

	// The errors are handled in RemoveTrackingParameters.
	parsedFeedURL, _ := url.Parse(feed.FeedURL)
	parsedSiteURL, _ := url.Parse(feed.SiteURL)

	blockRules := filter.ParseRules(user.BlockFilterEntryRules, feed.BlockFilterEntryRules)
	allowRules := filter.ParseRules(user.KeepFilterEntryRules, feed.KeepFilterEntryRules)
	slog.Debug("Filter rules",
		slog.String("user_block_filter_rules", user.BlockFilterEntryRules),
		slog.String("feed_block_filter_rules", feed.BlockFilterEntryRules),
		slog.String("user_keep_filter_rules", user.KeepFilterEntryRules),
		slog.String("feed_keep_filter_rules", feed.KeepFilterEntryRules),
		slog.Any("block_rules", blockRules),
		slog.Any("allow_rules", allowRules),
		slog.String("user_id", user.ID),
		slog.String("feed_id", feed.ID),
	)

	requestBuilder := fetcher.NewRequestBuilder().
		WithUserAgent(feed.UserAgent, opts.HTTPClientUserAgent).
		WithCookie(feed.Cookie, feed.FeedURL).
		WithTimeout(opts.HTTPClientTimeout).
		WithProxyRotator(proxyrotator.ProxyRotatorInstance).
		WithCustomFeedProxyURL(feed.ProxyURL).
		WithCustomApplicationProxyURL(opts.HTTPClientProxyURL).
		UseCustomApplicationProxyURL(feed.FetchViaProxy).
		IgnoreTLSErrors(feed.AllowSelfSignedCertificates).
		DisableHTTP2(feed.DisableHTTP2)

	// Processing older entries first ensures that their creation timestamp is lower than newer entries.
	for _, entry := range slices.Backward(feed.Entries) {
		slog.Debug("Processing entry",
			slog.String("user_id", user.ID),
			slog.String("entry_url", entry.URL),
			slog.String("entry_hash", entry.Hash),
			slog.String("entry_title", entry.Title),
			slog.String("feed_id", feed.ID),
			slog.String("feed_url", urllib.RedactedURL(feed.FeedURL)),
		)

		if filter.IsBlockedEntry(blockRules, allowRules, feed, entry) {
			slog.Debug("Entry is blocked by filter rules",
				slog.String("user_id", user.ID),
				slog.String("entry_url", entry.URL),
				slog.String("entry_hash", entry.Hash),
				slog.String("entry_title", entry.Title),
				slog.String("feed_id", feed.ID),
				slog.String("feed_url", urllib.RedactedURL(feed.FeedURL)),
				slog.String("filter_stage", "before_scrape"),
			)
			continue
		}

		parsedInputURL, _ := url.Parse(entry.URL)
		if cleanedURL, err := urlcleaner.RemoveTrackingParameters(parsedFeedURL, parsedSiteURL, parsedInputURL); err == nil {
			entry.URL = cleanedURL
		}

		webpageBaseURL := ""
		entry.URL = rewrite.RewriteEntryURL(feed, entry)
		entryIsNew, isNewErr := store.IsNewEntry(feed.ID, entry.Hash)
		if isNewErr != nil {
			slog.Warn("Unable to determine whether the entry is new",
				slog.String("feed_id", feed.ID),
				slog.String("entry_hash", entry.Hash),
				slog.Any("error", isNewErr),
			)
			// Treat an unknown entry as EXISTING: re-scraping a page on every
			// refresh because a lookup failed would be the worse failure.
			entryIsNew = false
		}
		contentExtractedSuccessfully := false
		if feed.Crawler && (entryIsNew || forceRefresh) {
			slog.Debug("Scraping entry",
				slog.String("user_id", user.ID),
				slog.String("entry_url", entry.URL),
				slog.String("entry_hash", entry.Hash),
				slog.String("entry_title", entry.Title),
				slog.String("feed_id", feed.ID),
				slog.String("feed_url", urllib.RedactedURL(feed.FeedURL)),
				slog.Bool("entry_is_new", entryIsNew),
				slog.Bool("force_refresh", forceRefresh),
			)

			scrapedPageBaseURL, extractedContent, scraperErr := scraper.ScrapeWebsite(
				requestBuilder,
				entry.URL,
				feed.ScraperRules,
				opts.HTTPClientMaxBodySize,
			)

			if scrapedPageBaseURL != "" {
				webpageBaseURL = scrapedPageBaseURL
			}

			if scraperErr != nil {
				slog.Warn("Unable to scrape entry",
					slog.String("user_id", user.ID),
					slog.String("entry_url", entry.URL),
					slog.String("feed_id", feed.ID),
					slog.String("feed_url", urllib.RedactedURL(feed.FeedURL)),
					slog.Any("error", scraperErr),
				)
			} else if extractedContent != "" {
				// We replace the entry content only if the scraper doesn't return any error.
				entry.Content = minifyContent(extractedContent)
				contentExtractedSuccessfully = true
			}
		}

		rewrite.ApplyContentRewriteRules(entry, feed.RewriteRules)

		// Re-run filters only when extracted content replaced entry.Content.
		if contentExtractedSuccessfully && filter.IsBlockedEntry(blockRules, allowRules, feed, entry) {
			slog.Debug("Entry is blocked by filter rules",
				slog.String("user_id", user.ID),
				slog.String("entry_url", entry.URL),
				slog.String("entry_hash", entry.Hash),
				slog.String("entry_title", entry.Title),
				slog.String("feed_id", feed.ID),
				slog.String("feed_url", urllib.RedactedURL(feed.FeedURL)),
				slog.String("filter_stage", "after_scrape"),
			)
			continue
		}

		if webpageBaseURL == "" {
			webpageBaseURL = entry.URL
		}

		// The sanitizer should always run at the end of the process to make sure unsafe HTML is filtered out.
		entry.Content = sanitizer.SanitizeHTML(webpageBaseURL, entry.Content, &sanitizer.SanitizerOptions{OpenLinksInNewTab: user.OpenExternalLinksInNewTab})

		updateEntryReadingTime(store, opts, feed, entry, entryIsNew, user)

		filteredEntries = append(filteredEntries, entry)
	}

	if user.ShowReadingTime && shouldFetchYouTubeWatchTimeInBulk(opts) {
		fetchYouTubeWatchTimeInBulk(opts, filteredEntries)
	}

	feed.Entries = filteredEntries
}

// ProcessEntryWebPage re-fetches one entry's page on demand — the reader's
// "fetch original content" action.
func ProcessEntryWebPage(opts Options, feed *model.Feed, entry *model.Entry, user *model.User) error {
	entry.URL = rewrite.RewriteEntryURL(feed, entry)

	requestBuilder := fetcher.NewRequestBuilder().
		WithUserAgent(feed.UserAgent, opts.HTTPClientUserAgent).
		WithCookie(feed.Cookie, feed.FeedURL).
		WithTimeout(opts.HTTPClientTimeout).
		WithProxyRotator(proxyrotator.ProxyRotatorInstance).
		WithCustomFeedProxyURL(feed.ProxyURL).
		WithCustomApplicationProxyURL(opts.HTTPClientProxyURL).
		UseCustomApplicationProxyURL(feed.FetchViaProxy).
		IgnoreTLSErrors(feed.AllowSelfSignedCertificates).
		DisableHTTP2(feed.DisableHTTP2)

	webpageBaseURL, extractedContent, scraperErr := scraper.ScrapeWebsite(
		requestBuilder,
		entry.URL,
		feed.ScraperRules,
		opts.HTTPClientMaxBodySize,
	)

	if scraperErr != nil {
		return scraperErr
	}

	if extractedContent != "" {
		entry.Content = minifyContent(extractedContent)
		if user.ShowReadingTime {
			entry.ReadingTime = readingtime.EstimateReadingTime(entry.Content, user.DefaultReadingSpeed, user.CJKReadingSpeed)
		}
	}

	rewrite.ApplyContentRewriteRules(entry, entry.Feed.RewriteRules)
	entry.Content = sanitizer.SanitizeHTML(webpageBaseURL, entry.Content, &sanitizer.SanitizerOptions{OpenLinksInNewTab: user.OpenExternalLinksInNewTab})

	return nil
}
