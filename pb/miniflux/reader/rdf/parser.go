// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package rdf

import (
	"io"

	"github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/xml"
)

// Parse returns a normalized feed struct from a RDF feed.
func Parse(baseURL string, data io.ReadSeeker) (*model.Feed, error) {
	xmlFeed := new(rdf)
	if err := xml.NewXMLDecoder(data).Decode(xmlFeed); err != nil {
		return nil, errors.Wrap(err, "rdf: unable to parse feed")
	}

	adapter := &rdfAdapter{xmlFeed}
	return adapter.buildFeed(baseURL), nil
}
