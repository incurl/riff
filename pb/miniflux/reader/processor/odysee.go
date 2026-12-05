// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package processor

import (
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

func shouldFetchOdyseeWatchTime(opts Options, entry *model.Entry) bool {
	if !opts.FetchOdyseeWatchTime {
		return false
	}

	return urllib.DomainWithoutWWW(entry.URL) == "odysee.com"
}

func fetchOdyseeWatchTime(opts Options, websiteURL string) (int, error) {
	return fetchWatchTime(opts, websiteURL, `meta[property="og:video:duration"]`, false)
}
