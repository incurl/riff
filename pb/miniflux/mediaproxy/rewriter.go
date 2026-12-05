// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mediaproxy

import (
	"net/url"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/incurl/riff/pb/miniflux/reader/sanitizer"
)

type urlProxyRewriter func(url string) string

// RewriteDocumentWithRelativeProxyURL rewrites a document's media URLs to this
// instance's proxy route.
func (o Options) RewriteDocumentWithRelativeProxyURL(htmlDocument string) string {
	return o.genericProxyRewriter(o.ProxifyRelativeURL, htmlDocument)
}

// RewriteDocumentWithAbsoluteProxyURL rewrites a document's media URLs to
// absolute proxy URLs.
func (o Options) RewriteDocumentWithAbsoluteProxyURL(htmlDocument string) string {
	return o.genericProxyRewriter(o.ProxifyAbsoluteURL, htmlDocument)
}

// genericProxyRewriter walks the document and rewrites the media attributes of
// the configured resource types.
//
// The document is returned UNCHANGED on any failure — an unparseable document,
// or one with no body to serialise. A media proxy that drops an entry's body
// to avoid one broken image would be a worse failure than the one it prevents.
func (o Options) genericProxyRewriter(proxifyFunction urlProxyRewriter, htmlDocument string) string {
	proxyOption := o.Mode
	if proxyOption == "" || proxyOption == "none" {
		return htmlDocument
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlDocument))
	if err != nil {
		return htmlDocument
	}

	for _, mediaType := range o.ResourceTypes {
		switch mediaType {
		case "image":
			doc.Find("img, picture source").Each(func(_ int, img *goquery.Selection) {
				if srcAttrValue, ok := img.Attr("src"); ok {
					if shouldProxifyURL(srcAttrValue, proxyOption) {
						img.SetAttr("src", proxifyFunction(srcAttrValue))
					}
				}

				if srcsetAttrValue, ok := img.Attr("srcset"); ok {
					proxifySourceSet(img, proxifyFunction, proxyOption, srcsetAttrValue)
				}
			})

			// A video's poster is an IMAGE, so it is rewritten with the images
			// — unless `video` is also configured, in which case the video case
			// below owns it and rewriting it twice would double-encode the URL.
			if !slices.Contains(o.ResourceTypes, "video") {
				doc.Find("video").Each(func(_ int, video *goquery.Selection) {
					if posterAttrValue, ok := video.Attr("poster"); ok {
						if shouldProxifyURL(posterAttrValue, proxyOption) {
							video.SetAttr("poster", proxifyFunction(posterAttrValue))
						}
					}
				})
			}

		case "audio":
			doc.Find("audio, audio source").Each(func(_ int, audio *goquery.Selection) {
				if srcAttrValue, ok := audio.Attr("src"); ok {
					if shouldProxifyURL(srcAttrValue, proxyOption) {
						audio.SetAttr("src", proxifyFunction(srcAttrValue))
					}
				}
			})

		case "video":
			doc.Find("video, video source").Each(func(_ int, video *goquery.Selection) {
				if srcAttrValue, ok := video.Attr("src"); ok {
					if shouldProxifyURL(srcAttrValue, proxyOption) {
						video.SetAttr("src", proxifyFunction(srcAttrValue))
					}
				}

				if posterAttrValue, ok := video.Attr("poster"); ok {
					if shouldProxifyURL(posterAttrValue, proxyOption) {
						video.SetAttr("poster", proxifyFunction(posterAttrValue))
					}
				}
			})

		default:
			// An unrecognised resource type proxies nothing. Silently treating
			// it as "all" would route media through the proxy that the
			// operator did not ask for.
		}
	}

	output, err := doc.FindMatcher(goquery.Single("body")).Html()
	if err != nil {
		return htmlDocument
	}

	return output
}

// proxifySourceSet rewrites every candidate in a `srcset`, which is a
// comma-separated list of `url descriptor` pairs rather than a single URL.
func proxifySourceSet(element *goquery.Selection, proxifyFunction urlProxyRewriter, proxyOption, srcsetAttrValue string) {
	imageCandidates := sanitizer.ParseSrcSetAttribute(srcsetAttrValue)

	for _, imageCandidate := range imageCandidates {
		if shouldProxifyURL(imageCandidate.ImageURL, proxyOption) {
			imageCandidate.ImageURL = proxifyFunction(imageCandidate.ImageURL)
		}
	}

	element.SetAttr("srcset", imageCandidates.String())
}

// shouldProxifyURL reports whether a URL is one the proxy should handle.
//
// A relative URL is never proxied: it resolves against the page, so rewriting
// it would point at this instance's own path.
func shouldProxifyURL(mediaURL, mediaProxyOption string) bool {
	parsedURL, err := url.Parse(mediaURL)
	if err != nil || !parsedURL.IsAbs() || parsedURL.Host == "" {
		return false
	}

	switch {
	case mediaProxyOption == "all" && (strings.EqualFold(parsedURL.Scheme, "http") || strings.EqualFold(parsedURL.Scheme, "https")):
		return true
	case mediaProxyOption != "none" && strings.EqualFold(parsedURL.Scheme, "http"):
		return true
	default:
		return false
	}
}

// ShouldProxifyURLWithMimeType reports whether an enclosure's URL should be
// proxied, given its MIME type.
//
// The MIME check is what keeps an audio enclosure out of an image-only proxy
// configuration; without it a podcast would be routed through a proxy the
// operator only meant to use for pictures.
func ShouldProxifyURLWithMimeType(mediaURL, mediaMimeType, mediaProxyOption string, mediaProxyResourceTypes []string) bool {
	if !shouldProxifyURL(mediaURL, mediaProxyOption) {
		return false
	}

	mediaMimeType = strings.ToLower(mediaMimeType)

	for _, mediaType := range mediaProxyResourceTypes {
		if strings.HasPrefix(mediaMimeType, mediaType+"/") {
			return true
		}
	}

	return false
}
