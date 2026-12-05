// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package mediaproxy rewrites the media URLs inside an entry's HTML so they
// are fetched through the instance rather than by the reader's browser.
//
// Upstream's version reads its settings from the package-level `config.Opts`
// global. The port passes them in as an [Options] value instead, because the
// settings live in the instance database: a global populated at boot would
// keep proxying (or not proxying) after an operator changed the setting, and
// there would be no way for a test to exercise both modes in one process.
package mediaproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
)

// Options is the media proxy's configuration.
//
// The zero value is the SAFE default: proxying is off, so a misconfigured or
// unset instance serves the publisher's own URLs rather than silently routing
// every image through itself.
type Options struct {
	// Mode is upstream's `MEDIA_PROXY_MODE`: `none` (the default), `http-only`
	// (proxy plain-HTTP media only) or `all` (proxy both HTTP and HTTPS).
	//
	// The distinction matters for privacy: an `http` image inside an `https`
	// page is blocked as mixed content by the browser, so `http-only` exists to
	// make those images load at all, while `all` is the choice for a reader who
	// does not want the publisher to see their IP address.
	Mode string
	// ResourceTypes is upstream's `MEDIA_PROXY_RESOURCE_TYPES`: which media
	// kinds to rewrite, from `image`, `audio` and `video`.
	ResourceTypes []string
	// PrivateKey signs the proxied URL's digest, so a caller cannot use the
	// proxy as an open relay to fetch arbitrary URLs.
	PrivateKey []byte
	// CustomProxyURL, when set, is an external proxy the URLs are rewritten to
	// instead of this instance's own route.
	CustomProxyURL *url.URL
	// BasePath is the mount path the proxy route lives under (`/flux`).
	BasePath string
	// RootURL is the instance's absolute origin, used by the absolute form.
	RootURL string
}

// Enabled reports whether any rewriting happens at all.
func (o Options) Enabled() bool {
	return o.Mode != "" && o.Mode != "none"
}

// ProxifyRelativeURL rewrites a media URL to this instance's proxy route.
func (o Options) ProxifyRelativeURL(mediaURL string) string {
	if mediaURL == "" {
		return ""
	}

	if o.CustomProxyURL != nil {
		return o.proxifyWithCustomProxy(mediaURL)
	}

	mediaURLBytes := []byte(mediaURL)

	mac := hmac.New(sha256.New, o.PrivateKey)
	mac.Write(mediaURLBytes)
	digest := mac.Sum(nil)

	// Preserve the configured base path so proxied URLs still work when the
	// module is served from a subfolder — which it always is here (`/flux`).
	return fmt.Sprintf("%s/proxy/%s/%s",
		o.BasePath,
		base64.URLEncoding.EncodeToString(digest),
		base64.URLEncoding.EncodeToString(mediaURLBytes),
	)
}

// ProxifyAbsoluteURL rewrites a media URL to an absolute proxy URL.
//
// The absolute form is what an API client and a feed reader's notification
// email need: a relative URL is meaningless outside the page it was rendered
// on. A URL that cannot be joined is returned unchanged rather than dropped —
// a broken image is better than a missing one.
func (o Options) ProxifyAbsoluteURL(mediaURL string) string {
	if mediaURL == "" {
		return ""
	}

	if o.CustomProxyURL != nil {
		return o.proxifyWithCustomProxy(mediaURL)
	}

	// The proxified URL is relative to the root URL.
	proxifiedURL := o.ProxifyRelativeURL(mediaURL)
	absoluteURL, err := url.JoinPath(o.RootURL, proxifiedURL)
	if err != nil {
		return mediaURL
	}

	return absoluteURL
}

// proxifyWithCustomProxy hands the URL to an external proxy verbatim.
func (o Options) proxifyWithCustomProxy(mediaURL string) string {
	if o.CustomProxyURL == nil {
		return mediaURL
	}

	absoluteURL := o.CustomProxyURL.JoinPath(base64.URLEncoding.EncodeToString([]byte(mediaURL)))
	return absoluteURL.String()
}
