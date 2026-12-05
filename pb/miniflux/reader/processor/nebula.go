// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package processor

import (
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

func shouldFetchNebulaWatchTime(opts Options, entry *model.Entry) bool {
	if !opts.FetchNebulaWatchTime {
		return false
	}

	return urllib.DomainWithoutWWW(entry.URL) == "nebula.tv"
}

func fetchNebulaWatchTime(opts Options, websiteURL string) (int, error) {
	return fetchWatchTime(opts, websiteURL, `meta[property="video:duration"]`, false)
}
