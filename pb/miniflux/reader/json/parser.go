// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package json parses a JSON Feed document.
//
// directory is the JSON Feed parser — renaming it to `jsonfeed` would diverge
// from upstream for a lint preference, and every caller already aliases the
// stdlib `encoding/json` explicitly.
//
// directory IS the JSON Feed parser. Renaming it would diverge from upstream
// for a lint preference; every caller aliases `encoding/json` explicitly.
//
//nolint:revive // package-naming: upstream names this package `json`, and the
package json

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"

	"github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/model"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// Parse returns a normalized feed struct from a JSON feed.
func Parse(baseURL string, data io.Reader) (*model.Feed, error) {
	reader := bufio.NewReader(data)

	// RFC 8259 allows parsers to ignore a leading UTF-8 byte order mark,
	// but encoding/json rejects it.
	if prefix, err := reader.Peek(len(utf8BOM)); err == nil && bytes.Equal(prefix, utf8BOM) {
		reader.Discard(len(utf8BOM))
	}

	jsonFeed := new(JSONFeed)
	if err := json.NewDecoder(reader).Decode(jsonFeed); err != nil {
		return nil, errors.Wrap(err, "json: unable to parse feed")
	}

	return NewJSONAdapter(jsonFeed).BuildFeed(baseURL), nil
}
