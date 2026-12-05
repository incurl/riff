// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package handler

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	pkgerrors "github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/locale"
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
	"github.com/incurl/riff/pb/miniflux/reader/icon"
	"github.com/incurl/riff/pb/miniflux/reader/parser"
	"github.com/incurl/riff/pb/miniflux/reader/processor"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

var (
	ErrCategoryNotFound = errors.New("fetcher: category not found")
	ErrFeedNotFound     = errors.New("fetcher: feed not found")
	ErrDuplicatedFeed   = errors.New("fetcher: duplicated feed")
)

// getTranslatedLocalizedError records a fetch or parse failure on the feed and
// returns the error in the READER'S language.
//
// Recording it is the point: `parsing_error_count` is what makes the next
// scheduler tick skip a feed that keeps failing, and the translated message is
// what the reader sees beside the broken feed. A failure that is only logged
// would leave a feed polled forever with nothing to show for it.
func getTranslatedLocalizedError(store Store, userID string, originalFeed *model.Feed, localizedError *locale.LocalizedErrorWrapper) *locale.LocalizedErrorWrapper {
	user, storeErr := store.UserByID(userID)
	if storeErr != nil {
		return locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}
	originalFeed.WithTranslatedErrorMessage(localizedError.Translate(user.Language))
	if err := store.UpdateFeedError(originalFeed); err != nil {
		// The failure is already the answer to this call; a failed write of it
		// must not replace the more useful error with a database one.
		slog.Warn("Unable to record the feed error",
			slog.String("feed_id", originalFeed.ID),
			slog.Any("error", err),
		)
	}
	return localizedError
}

func CreateFeedFromSubscriptionDiscovery(store Store, opts Options, userID string, feedCreationRequest *model.FeedCreationRequestFromSubscriptionDiscovery) (*model.Feed, *locale.LocalizedErrorWrapper) {
	slog.Debug("Begin feed creation process from subscription discovery",
		slog.String("user_id", userID),
		slog.String("feed_url", urllib.RedactedURL(feedCreationRequest.FeedURL)),
		slog.String("proxy_url", feedCreationRequest.ProxyURL),
	)

	categoryExists, storeErr := store.CategoryIDExists(userID, feedCreationRequest.CategoryID)
	if storeErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}
	if !categoryExists {
		return nil, locale.NewLocalizedErrorWrapper(ErrCategoryNotFound, "error.category_not_found")
	}

	if store.FeedURLExists(userID, feedCreationRequest.FeedURL) {
		return nil, locale.NewLocalizedErrorWrapper(ErrDuplicatedFeed, "error.duplicated_feed")
	}

	subscription, parseErr := parser.ParseFeed(feedCreationRequest.FeedURL, feedCreationRequest.Content)
	if parseErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(parseErr, "error.unable_to_parse_feed", parseErr)
	}

	subscription.UserID = userID
	subscription.UserAgent = feedCreationRequest.UserAgent
	subscription.Cookie = feedCreationRequest.Cookie
	subscription.Username = feedCreationRequest.Username
	subscription.Password = feedCreationRequest.Password
	subscription.Crawler = feedCreationRequest.Crawler
	subscription.IgnoreEntryUpdates = feedCreationRequest.IgnoreEntryUpdates
	subscription.Disabled = feedCreationRequest.Disabled
	subscription.IgnoreHTTPCache = feedCreationRequest.IgnoreHTTPCache
	subscription.AllowSelfSignedCertificates = feedCreationRequest.AllowSelfSignedCertificates
	subscription.FetchViaProxy = feedCreationRequest.FetchViaProxy
	subscription.ScraperRules = feedCreationRequest.ScraperRules
	subscription.RewriteRules = feedCreationRequest.RewriteRules
	subscription.BlocklistRules = feedCreationRequest.BlocklistRules
	subscription.KeeplistRules = feedCreationRequest.KeeplistRules
	subscription.URLRewriteRules = feedCreationRequest.URLRewriteRules
	subscription.BlockFilterEntryRules = feedCreationRequest.BlockFilterEntryRules
	subscription.KeepFilterEntryRules = feedCreationRequest.KeepFilterEntryRules
	subscription.EtagHeader = feedCreationRequest.ETag
	subscription.LastModifiedHeader = feedCreationRequest.LastModified
	subscription.FeedURL = feedCreationRequest.FeedURL
	subscription.DisableHTTP2 = feedCreationRequest.DisableHTTP2
	subscription.WithCategoryID(feedCreationRequest.CategoryID)
	subscription.ProxyURL = feedCreationRequest.ProxyURL
	subscription.CheckedNow()

	processor.ProcessFeedEntries(store, opts.Processor(), subscription, userID, true)

	if storeErr := store.CreateFeed(subscription); storeErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}

	// THE ENTRIES ARE STORED NOW, not on the next poll.
	//
	// `store.CreateFeed` writes the FEED ROW and nothing else — it does not touch
	// `subscription.Entries`. So a reader who subscribed saw an empty list until the
	// scheduler happened to run, which is indistinguishable from a feed that does
	// not work. Upstream stores the parsed entries inside its own create, in the same
	// transaction; this is that step.
	//
	// `updateExistingEntries` is FALSE because a feed that has just been created has
	// no existing entries to update — the flag only decides what happens to a hash
	// that is already stored, and here nothing is.
	if _, storeErr := store.RefreshFeedEntries(userID, subscription.ID, subscription.Entries, false); storeErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}

	slog.Debug("Created feed",
		slog.String("user_id", userID),
		slog.String("feed_id", subscription.ID),
		slog.String("feed_url", urllib.RedactedURL(subscription.FeedURL)),
	)

	icon.NewIconChecker(store, opts.Icon(), subscription).UpdateOrCreateFeedIcon()

	return subscription, nil
}

// parseFailureContext says what the server ACTUALLY sent.
//
// A parse error on its own cannot tell "the XML is malformed" from "the server
// answered an HTML challenge page", and for a URL behind a CDN or a bot filter
// the second is by far the likelier. Without this the reader sees an XML syntax
// error and concludes the feed is broken, when the truth is that their instance
// was served something else entirely — a block page, a login wall, a cookie
// notice.
//
// The sniff is short and the snippet is the reader's own subscription, so nothing
// is disclosed to anybody who could not already fetch it.
func parseFailureContext(contentType string, body []byte) string {
	if contentType == "" {
		contentType = "no content type"
	}

	snippet := strings.Join(strings.Fields(string(body)), " ")
	if len(snippet) > 80 {
		snippet = snippet[:80] + "..."
	}

	if snippet == "" {
		return fmt.Sprintf("the server answered %s with an empty body", contentType)
	}

	return fmt.Sprintf("the server answered %s, and the body begins %q", contentType, snippet)
}

// CreateFeed fetch, parse and store a new feed.
func CreateFeed(store Store, opts Options, userID string, feedCreationRequest *model.FeedCreationRequest) (*model.Feed, *locale.LocalizedErrorWrapper) {
	slog.Debug("Begin feed creation process",
		slog.String("user_id", userID),
		slog.String("feed_url", urllib.RedactedURL(feedCreationRequest.FeedURL)),
		slog.String("proxy_url", feedCreationRequest.ProxyURL),
	)

	categoryExists, storeErr := store.CategoryIDExists(userID, feedCreationRequest.CategoryID)
	if storeErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}
	if !categoryExists {
		return nil, locale.NewLocalizedErrorWrapper(ErrCategoryNotFound, "error.category_not_found")
	}

	requestBuilder := RequestBuilder(opts, IdentityFromCreationRequest(feedCreationRequest))

	//nolint:bodyclose // the response handler owns the body and Close() releases it.
	responseHandler := fetcher.NewResponseHandler(requestBuilder.ExecuteRequest(feedCreationRequest.FeedURL))
	defer responseHandler.Close()

	if localizedError := responseHandler.LocalizedError(); localizedError != nil {
		slog.Warn("Unable to fetch feed", slog.String("feed_url", urllib.RedactedURL(feedCreationRequest.FeedURL)), slog.Any("error", localizedError.Error()))
		return nil, localizedError
	}

	responseBody, localizedError := responseHandler.ReadBody(opts.HTTPClientMaxBodySize)
	if localizedError != nil {
		slog.Warn("Unable to fetch feed", slog.String("feed_url", urllib.RedactedURL(feedCreationRequest.FeedURL)), slog.Any("error", localizedError.Error()))
		return nil, localizedError
	}

	if store.FeedURLExists(userID, responseHandler.EffectiveURL()) {
		return nil, locale.NewLocalizedErrorWrapper(ErrDuplicatedFeed, "error.duplicated_feed")
	}

	subscription, parseErr := parser.ParseFeed(responseHandler.EffectiveURL(), bytes.NewReader(responseBody))
	if parseErr != nil {
		detailed := pkgerrors.Wrapf(parseErr, "%s", parseFailureContext(responseHandler.ContentType(), responseBody))
		return nil, locale.NewLocalizedErrorWrapper(detailed, "error.unable_to_parse_feed", detailed)
	}

	subscription.UserID = userID
	subscription.UserAgent = feedCreationRequest.UserAgent
	subscription.Cookie = feedCreationRequest.Cookie
	subscription.Username = feedCreationRequest.Username
	subscription.Password = feedCreationRequest.Password
	subscription.Crawler = feedCreationRequest.Crawler
	subscription.IgnoreEntryUpdates = feedCreationRequest.IgnoreEntryUpdates
	subscription.Disabled = feedCreationRequest.Disabled
	subscription.IgnoreHTTPCache = feedCreationRequest.IgnoreHTTPCache
	subscription.AllowSelfSignedCertificates = feedCreationRequest.AllowSelfSignedCertificates
	subscription.DisableHTTP2 = feedCreationRequest.DisableHTTP2
	subscription.FetchViaProxy = feedCreationRequest.FetchViaProxy
	subscription.ScraperRules = feedCreationRequest.ScraperRules
	subscription.RewriteRules = feedCreationRequest.RewriteRules
	subscription.URLRewriteRules = feedCreationRequest.URLRewriteRules
	subscription.BlocklistRules = feedCreationRequest.BlocklistRules
	subscription.KeeplistRules = feedCreationRequest.KeeplistRules
	subscription.BlockFilterEntryRules = feedCreationRequest.BlockFilterEntryRules
	subscription.KeepFilterEntryRules = feedCreationRequest.KeepFilterEntryRules
	subscription.HideGlobally = feedCreationRequest.HideGlobally
	subscription.NoMediaPlayer = feedCreationRequest.NoMediaPlayer
	subscription.EtagHeader = responseHandler.ETag()
	subscription.LastModifiedHeader = responseHandler.LastModified()
	subscription.FeedURL = responseHandler.EffectiveURL()
	subscription.ProxyURL = feedCreationRequest.ProxyURL
	subscription.WithCategoryID(feedCreationRequest.CategoryID)
	subscription.CheckedNow()

	processor.ProcessFeedEntries(store, opts.Processor(), subscription, userID, true)

	if storeErr := store.CreateFeed(subscription); storeErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}

	// THE ENTRIES ARE STORED NOW, not on the next poll.
	//
	// store.CreateFeed writes the FEED ROW and nothing else - it never touches
	// subscription.Entries. So a reader who subscribed saw an empty list until the
	// scheduler happened to poll, which is indistinguishable from a feed that does
	// not work. Upstream stores the parsed entries inside its own create.
	//
	// updateExistingEntries is FALSE because a feed that has just been created has
	// no existing entries to update; the flag only decides what happens to a hash
	// that is already stored, and here nothing is.
	if _, storeErr := store.RefreshFeedEntries(userID, subscription.ID, subscription.Entries, false); storeErr != nil {
		return nil, locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}

	slog.Debug("Created feed",
		slog.String("user_id", userID),
		slog.String("feed_id", subscription.ID),
		slog.String("feed_url", urllib.RedactedURL(subscription.FeedURL)),
	)

	icon.NewIconChecker(store, opts.Icon(), subscription).UpdateOrCreateFeedIcon()

	return subscription, nil
}

// RefreshFeed refreshes a feed.
// RefreshFeed polls one feed and stores whatever changed.
//
// It is the whole refresh contract in one function, and the order of its steps
// is load-bearing:
//
//   - the scheduler's clock is advanced BEFORE the fetch, so a feed that fails
//     still moves forward and the next tick does not re-select it;
//   - a rate-limited response raises the interval by its own Retry-After;
//   - a conditional GET that answers 304 stores nothing and costs no parse;
//   - the entries are written through RefreshFeedEntries, whose (feed, hash)
//     index makes a repeated item a no-op rather than a duplicate;
//   - the error counter is reset only after a SUCCESSFUL refresh.
//
// forceRefresh skips the conditional GET and re-processes existing entries,
// which is what the reader's "refresh this feed now" action means.
func RefreshFeed(store Store, opts Options, userID, feedID string, forceRefresh bool) *locale.LocalizedErrorWrapper {
	slog.Debug("Begin feed refresh process",
		slog.String("user_id", userID),
		slog.String("feed_id", feedID),
		slog.Bool("force_refresh", forceRefresh),
	)

	originalFeed, storeErr := store.FeedByID(userID, feedID)
	if storeErr != nil {
		return locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
	}

	if originalFeed == nil {
		return locale.NewLocalizedErrorWrapper(ErrFeedNotFound, "error.feed_not_found")
	}

	weeklyEntryCount := 0
	if opts.Polling.Scheduler == model.SchedulerEntryFrequency {
		var weeklyCountErr error
		weeklyEntryCount, weeklyCountErr = store.WeeklyFeedEntryCount(userID, feedID)
		if weeklyCountErr != nil {
			return locale.NewLocalizedErrorWrapper(weeklyCountErr, "error.database_error", weeklyCountErr)
		}
	}

	originalFeed.CheckedNow()
	originalFeed.ScheduleNextCheck(weeklyEntryCount, 0, opts.Polling)

	requestBuilder := RequestBuilder(opts, IdentityFromFeed(originalFeed))

	ignoreHTTPCache := originalFeed.IgnoreHTTPCache || forceRefresh
	if !ignoreHTTPCache {
		requestBuilder = requestBuilder.
			WithETag(originalFeed.EtagHeader).
			WithLastModified(originalFeed.LastModifiedHeader)
	}

	//nolint:bodyclose // the response handler owns the body and Close() releases it.
	responseHandler := fetcher.NewResponseHandler(requestBuilder.ExecuteRequest(originalFeed.FeedURL))
	defer responseHandler.Close()

	if responseHandler.IsRateLimited() {
		retryDelay := responseHandler.ParseRetryDelay()
		calculatedNextCheckInterval := originalFeed.ScheduleNextCheck(weeklyEntryCount, retryDelay, opts.Polling)

		slog.Warn("Feed is rate limited",
			slog.String("feed_url", urllib.RedactedURL(originalFeed.FeedURL)),
			slog.Int("retry_delay_in_seconds", int(retryDelay.Seconds())),
			slog.Int("calculated_next_check_interval_in_minutes", int(calculatedNextCheckInterval.Minutes())),
			slog.Time("new_next_check_at", originalFeed.NextCheckAt),
		)
	}

	if localizedError := responseHandler.LocalizedError(); localizedError != nil {
		slog.Warn("Unable to fetch feed",
			slog.String("user_id", userID),
			slog.String("feed_id", feedID),
			slog.String("feed_url", urllib.RedactedURL(originalFeed.FeedURL)),
			slog.Any("error", localizedError.Error()),
		)
		return getTranslatedLocalizedError(store, userID, originalFeed, localizedError)
	}

	if store.AnotherFeedURLExists(userID, originalFeed.ID, responseHandler.EffectiveURL()) {
		localizedError := locale.NewLocalizedErrorWrapper(ErrDuplicatedFeed, "error.duplicated_feed")
		return getTranslatedLocalizedError(store, userID, originalFeed, localizedError)
	}

	if ignoreHTTPCache || responseHandler.IsModified(originalFeed.EtagHeader, originalFeed.LastModifiedHeader) {
		slog.Debug("Feed modified",
			slog.String("user_id", userID),
			slog.String("feed_id", feedID),
			slog.String("etag_header", originalFeed.EtagHeader),
			slog.String("last_modified_header", originalFeed.LastModifiedHeader),
		)

		responseBody, localizedError := responseHandler.ReadBody(opts.HTTPClientMaxBodySize)
		if localizedError != nil {
			slog.Warn("Unable to fetch feed", slog.String("feed_url", urllib.RedactedURL(originalFeed.FeedURL)), slog.Any("error", localizedError.Error()))
			return getTranslatedLocalizedError(store, userID, originalFeed, localizedError)
		}

		updatedFeed, parseErr := parser.ParseFeed(responseHandler.EffectiveURL(), bytes.NewReader(responseBody))
		if parseErr != nil {
			detailed := pkgerrors.Wrapf(parseErr, "%s", parseFailureContext(responseHandler.ContentType(), responseBody))
			localizedError := locale.NewLocalizedErrorWrapper(detailed, "error.unable_to_parse_feed", detailed)
			if errors.Is(parseErr, parser.ErrFeedFormatNotDetected) {
				localizedError = locale.NewLocalizedErrorWrapper(parseErr, "error.feed_format_not_detected", parseErr)
			}
			return getTranslatedLocalizedError(store, userID, originalFeed, localizedError)
		}

		// Use the RSS TTL value, or the Cache-Control or Expires HTTP headers if available.
		// Otherwise, we use the default value from the configuration (min interval parameter).
		feedTTLValue := updatedFeed.TTL
		cacheControlMaxAgeValue := responseHandler.CacheControlMaxAge()
		expiresValue := responseHandler.Expires()
		refreshDelay := max(feedTTLValue, cacheControlMaxAgeValue, expiresValue)

		// Set the next check at with updated arguments.
		calculatedNextCheckInterval := originalFeed.ScheduleNextCheck(weeklyEntryCount, refreshDelay, opts.Polling)

		slog.Debug("Updated next check date",
			slog.String("user_id", userID),
			slog.String("feed_id", feedID),
			slog.String("feed_url", urllib.RedactedURL(originalFeed.FeedURL)),
			slog.Int("feed_ttl_minutes", int(feedTTLValue.Minutes())),
			slog.Int("cache_control_max_age_in_minutes", int(cacheControlMaxAgeValue.Minutes())),
			slog.Int("expires_in_minutes", int(expiresValue.Minutes())),
			slog.Int("refresh_delay_in_minutes", int(refreshDelay.Minutes())),
			slog.Int("calculated_next_check_interval_in_minutes", int(calculatedNextCheckInterval.Minutes())),
			slog.Time("new_next_check_at", originalFeed.NextCheckAt),
		)

		originalFeed.Entries = updatedFeed.Entries
		processor.ProcessFeedEntries(store, opts.Processor(), originalFeed, userID, forceRefresh)

		// We don't update existing entries when the crawler is enabled (we crawl only inexisting entries).
		// We also skip updating existing entries if the feed has ignore_entry_updates enabled.
		// Unless it is forced to refresh.
		updateExistingEntries := forceRefresh || (!originalFeed.Crawler && !originalFeed.IgnoreEntryUpdates)
		newEntries, storeErr := store.RefreshFeedEntries(originalFeed.UserID, originalFeed.ID, originalFeed.Entries, updateExistingEntries)
		if storeErr != nil {
			localizedError := locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
			return getTranslatedLocalizedError(store, userID, originalFeed, localizedError)
		}

		// The 30+ third-party integrations are NOT ported (see the package
		// doc), so there is nothing to push newEntries to. They are still
		// RETURNED by RefreshFeedEntries, because the count is what a future
		// integration would consume and what the caller reports — dropping
		// them here would make the port's own bookkeeping wrong.
		_ = newEntries

		originalFeed.EtagHeader = responseHandler.ETag()
		originalFeed.LastModifiedHeader = responseHandler.LastModified()
		originalFeed.Language = updatedFeed.Language
		originalFeed.IconURL = updatedFeed.IconURL
		iconChecker := icon.NewIconChecker(store, opts.Icon(), originalFeed)
		if forceRefresh {
			iconChecker.UpdateOrCreateFeedIcon()
		} else {
			iconChecker.CreateFeedIconIfMissing()
		}
	} else {
		slog.Debug("Feed not modified",
			slog.String("user_id", userID),
			slog.String("feed_id", feedID),
		)

		// Last-Modified may be updated even if ETag is not. In this case, per
		// RFC9111 sections 3.2 and 4.3.4, the stored response must be updated.
		if responseHandler.LastModified() != "" {
			originalFeed.LastModifiedHeader = responseHandler.LastModified()
		}
	}

	originalFeed.ResetErrorCounter()

	if storeErr := store.UpdateFeed(originalFeed); storeErr != nil {
		localizedError := locale.NewLocalizedErrorWrapper(storeErr, "error.database_error", storeErr)
		return getTranslatedLocalizedError(store, userID, originalFeed, localizedError)
	}

	return nil
}
