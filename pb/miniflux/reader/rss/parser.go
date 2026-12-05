// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package rss

import (
	"io"

	"github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/xml"
)

// Parse returns a normalized feed struct from a RSS feed.
func Parse(baseURL string, data io.ReadSeeker) (*model.Feed, error) {
	rssFeed := new(rss)
	decoder := xml.NewXMLDecoder(data)
	decoder.DefaultSpace = "rss"
	if err := decoder.Decode(rssFeed); err != nil {
		return nil, errors.Wrap(err, "rss: unable to parse feed")
	}
	adapter := &rssAdapter{rssFeed}
	return adapter.buildFeed(baseURL), nil
}
