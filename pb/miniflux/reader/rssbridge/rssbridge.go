// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package rssbridge asks an RSS-Bridge instance which of its bridges can produce
// a feed for a given site.
//
// It is upstream's `internal/integration/rssbridge`, and it is here because it is
// part of feed DETECTION rather than one of the optional delivery integrations:
// without it, a site that publishes no feed of its own is reported as having none,
// even when the operator runs a bridge that could generate one.
//
// # It takes a RequestBuilder instead of building a client
//
// Upstream constructs its own `http.Client` here, with its own timeout and its own
// copy of the private-network switch. That is the shape this port deliberately
// avoids: the builder is where the SSRF guard lives (a dialer `Control` callback
// that runs after DNS resolution), and a second client assembled somewhere else is
// how a guard gets left out of one path. Passing the caller's builder means the
// bridge request carries the same policy, timeout and user agent as every other
// fetch in the module.
package rssbridge // import "github.com/incurl/riff/pb/miniflux/reader/rssbridge"

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/pkg/errors"

	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

// Bridge is one feed an RSS-Bridge instance can produce.
type Bridge struct {
	URL        string     `json:"url"`
	BridgeMeta BridgeMeta `json:"bridgeMeta"`
}

// BridgeMeta is the bridge's display name, shown as the subscription's title.
type BridgeMeta struct {
	Name string `json:"name"`
}

// DetectBridges returns the bridges the instance offers for websiteURL.
//
// A bridge with no matching bridge answers an EMPTY list and no error: that is a
// site RSS-Bridge does not know, not a failure. A bridge that is unreachable, or
// that answers something that is not JSON, IS an error — the difference matters
// to the caller, which would otherwise report "this site has no feed" for a
// misconfigured bridge.
func DetectBridges(
	requestBuilder *fetcher.RequestBuilder,
	maxBodySize int64,
	rssBridgeURL, rssBridgeToken, websiteURL string,
) ([]*Bridge, error) {
	endpointURL, err := url.Parse(rssBridgeURL)
	if err != nil {
		return nil, errors.Wrap(err, "rssbridge: unable to parse the bridge URL")
	}

	values := endpointURL.Query()
	if rssBridgeToken != "" {
		values.Add("token", rssBridgeToken)
	}
	values.Add("action", "findfeed")
	values.Add("format", "atom")
	values.Add("url", websiteURL)
	endpointURL.RawQuery = values.Encode()

	// The token travels in the query string, so the logged URL is the redacted
	// one — a bridge token in a log line is a credential in a log line.
	slog.Debug("Detecting RSS bridges", slog.String("url", urllib.RedactedURL(endpointURL.String())))

	//nolint:bodyclose // the response handler owns the body and Close() releases it.
	response, err := requestBuilder.ExecuteRequest(endpointURL.String())
	if err != nil {
		return nil, errors.Wrap(urllib.RedactURLInError(err), "rssbridge: unable to execute the request")
	}
	if response == nil {
		return nil, errors.New("rssbridge: the bridge answered no response")
	}

	responseHandler := fetcher.NewResponseHandler(response, nil)
	defer responseHandler.Close()

	switch {
	case response.StatusCode == http.StatusNotFound:
		// The bridge is running and does not know this site.
		return nil, nil
	case response.StatusCode >= http.StatusBadRequest:
		return nil, errors.Errorf("rssbridge: unexpected status code %d", response.StatusCode)
	}

	body, localizedError := responseHandler.ReadBody(maxBodySize)
	if localizedError != nil {
		return nil, errors.Wrap(localizedError.Error(), "rssbridge: unable to read the bridge response")
	}

	var bridgeResponse []*Bridge
	if err := json.Unmarshal(body, &bridgeResponse); err != nil {
		return nil, errors.Wrap(err, "rssbridge: unable to decode the bridge response")
	}

	for _, bridge := range bridgeResponse {
		if bridge == nil {
			continue
		}

		slog.Debug("Found RSS bridge",
			slog.String("name", bridge.BridgeMeta.Name),
			slog.String("url", bridge.URL),
		)

		// A bridge may name its feed relative to the instance's root, which is
		// how RSS-Bridge spells it.
		if strings.HasPrefix(bridge.URL, "./") {
			bridge.URL = rssBridgeURL + bridge.URL[2:]

			slog.Debug("Rewrote relative RSS bridge URL",
				slog.String("name", bridge.BridgeMeta.Name),
				slog.String("url", bridge.URL),
			)
		}

		// Upstream appends with '&' unconditionally. A bridge URL always carries a
		// query by then (the bridge's own parameters), so this is the right join in
		// practice; it is kept verbatim rather than "improved", because a differently
		// shaped URL here would be a feed URL that works here and not upstream.
		if rssBridgeToken != "" {
			bridge.URL += "&token=" + rssBridgeToken
		}
	}

	return bridgeResponse, nil
}
