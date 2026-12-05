// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package processor

import (
	"errors"
	"log/slog"
	"strconv"

	pkgerrors "github.com/pkg/errors"

	"github.com/PuerkitoBio/goquery"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/proxyrotator"
	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
	"github.com/incurl/riff/pb/miniflux/reader/readingtime"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

func fetchWatchTime(opts Options, websiteURL, query string, isoDate bool) (int, error) {
	requestBuilder := fetcher.NewRequestBuilder().
		WithTimeout(opts.HTTPClientTimeout).
		WithProxyRotator(proxyrotator.ProxyRotatorInstance)

	// The handler owns the response and closes it in Close.
	//nolint:bodyclose
	responseHandler := fetcher.NewResponseHandler(requestBuilder.ExecuteRequest(websiteURL))
	defer responseHandler.Close()

	if localizedError := responseHandler.LocalizedError(); localizedError != nil {
		slog.Warn("Unable to fetch watch time", slog.String("website_url", websiteURL), slog.Any("error", localizedError.Error()))
		return 0, localizedError.Error()
	}

	doc, docErr := goquery.NewDocumentFromReader(responseHandler.Body(opts.HTTPClientMaxBodySize))
	if docErr != nil {
		return 0, docErr
	}

	duration, exists := doc.FindMatcher(goquery.Single(query)).Attr("content")
	if !exists {
		return 0, errors.New("duration not found")
	}

	ret := 0
	if isoDate {
		parsedDuration, err := parseISO8601Duration(duration)
		if err != nil {
			return 0, pkgerrors.Errorf("unable to parse iso duration %s: %v", duration, err)
		}
		ret = int(parsedDuration.Minutes())
	} else {
		parsedDuration, err := strconv.Atoi(duration)
		if err != nil {
			return 0, pkgerrors.Errorf("unable to parse duration %s: %v", duration, err)
		}
		ret = parsedDuration / 60
	}
	return ret, nil
}

func updateEntryReadingTime(store Store, opts Options, feed *model.Feed, entry *model.Entry, entryIsNew bool, user *model.User) {
	if !user.ShowReadingTime {
		slog.Debug("Skip reading time estimation for this user", slog.String("user_id", user.ID))
		return
	}

	// Define watch time fetching scenarios
	watchTimeScenarios := [...]struct {
		shouldFetch func(*model.Entry) bool
		fetchFunc   func(string) (int, error)
		platform    string
	}{
		{func(e *model.Entry) bool { return shouldFetchYouTubeWatchTimeForSingleEntry(opts, e) },
			func(u string) (int, error) { return fetchYouTubeWatchTimeForSingleEntry(opts, u) }, "YouTube"},
		{func(e *model.Entry) bool { return shouldFetchNebulaWatchTime(opts, e) },
			func(u string) (int, error) { return fetchNebulaWatchTime(opts, u) }, "Nebula"},
		{func(e *model.Entry) bool { return shouldFetchOdyseeWatchTime(opts, e) },
			func(u string) (int, error) { return fetchOdyseeWatchTime(opts, u) }, "Odysee"},
		{func(e *model.Entry) bool { return shouldFetchBilibiliWatchTime(opts, e) },
			func(u string) (int, error) { return fetchBilibiliWatchTime(opts, u) }, "Bilibili"},
	}

	// Iterate through scenarios and attempt to fetch watch time
	for _, scenario := range watchTimeScenarios {
		if scenario.shouldFetch(entry) {
			if entryIsNew {
				if watchTime, err := scenario.fetchFunc(entry.URL); err != nil {
					slog.Warn("Unable to fetch watch time",
						slog.String("platform", scenario.platform),
						slog.String("user_id", user.ID),
						slog.String("entry_id", entry.ID),
						slog.String("entry_url", entry.URL),
						slog.String("feed_id", feed.ID),
						slog.String("feed_url", urllib.RedactedURL(feed.FeedURL)),
						slog.Any("error", err),
					)
				} else {
					entry.ReadingTime = watchTime
				}
			} else {
				entry.ReadingTime = store.GetReadTime(feed.ID, entry.Hash)
			}
			break
		}
	}

	// Fallback to text-based reading time estimation
	if entry.ReadingTime == 0 && entry.Content != "" {
		entry.ReadingTime = readingtime.EstimateReadingTime(entry.Content, user.DefaultReadingSpeed, user.CJKReadingSpeed)
	}
}
