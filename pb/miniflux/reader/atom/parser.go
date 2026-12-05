// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package atom

import (
	"io"

	"github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/model"
	xmldecoder "github.com/incurl/riff/pb/miniflux/reader/xml"
)

// Parse returns a normalized feed struct from a Atom feed.
func Parse(baseURL string, r io.ReadSeeker, version string) (*model.Feed, error) {
	switch version {
	case "0.3":
		atomFeed := new(atom03Feed)
		if err := xmldecoder.NewXMLDecoder(r).Decode(atomFeed); err != nil {
			return nil, errors.Wrap(err, "atom: unable to parse Atom 0.3 feed")
		}
		adapter := &atom03Adapter{atomFeed}
		return adapter.buildFeed(baseURL), nil
	default:
		atomFeed := new(atom10Feed)
		if err := xmldecoder.NewXMLDecoder(r).Decode(atomFeed); err != nil {
			return nil, errors.Wrap(err, "atom: unable to parse Atom 1.0 feed")
		}
		adapter := &atom10Adapter{atomFeed}
		return adapter.buildFeed(baseURL), nil
	}
}
