// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package opml

import (
	"encoding/xml"
	"errors"
	"io"

	"github.com/incurl/riff/pb/miniflux/reader/encoding"
)

// invalidDocumentError reports an unparseable OPML document.
//
// It exists because two facts have to survive together: the SENTINEL (so a
// caller can branch on errors.Is) and the decoder's own reason (so the message
// says what was wrong). Neither `fmt.Errorf("%w: %w", …)` with pkg/errors —
// whose Wrap chains only one cause — nor `errors.Join` — which separates with a
// newline — produces upstream's colon-separated message and the chain at once.
type invalidDocumentError struct {
	cause error
}

func (e *invalidDocumentError) Error() string {
	return ErrInvalidDocument.Error() + ": " + e.cause.Error()
}

// Unwrap exposes the sentinel first, then the cause, so errors.Is finds both.
func (e *invalidDocumentError) Unwrap() []error {
	return []error{ErrInvalidDocument, e.cause}
}

// ErrInvalidDocument is returned when the OPML document cannot be parsed.
var ErrInvalidDocument = errors.New("opml: invalid document")

// parse reads an OPML file and returns a list of subscription.
func parse(data io.Reader) ([]subcription, error) {
	opmlDocument := &opmlDocument{}
	decoder := xml.NewDecoder(data)
	decoder.Entity = xml.HTMLEntity
	decoder.Strict = false
	decoder.CharsetReader = encoding.CharsetReader

	if err := decoder.Decode(opmlDocument); err != nil {
		// The decoder reaches the end of the input without finding the root element, e.g. for an empty body.
		if errors.Is(err, io.EOF) {
			err = errors.New("no opml element found")
		}
		// BOTH errors must stay in the chain: the sentinel so a caller can
		// branch on `errors.Is(err, ErrInvalidDocument)`, and the decoder's
		// own error so the message says what was actually wrong. Wrapping one
		// inside the other loses the sentinel, because Wrap chains only its
		// cause. errors.Join keeps both but joins with a newline, and the
		// message upstream produces (and its test asserts) is colon-separated
		// — so the message is built here and the chain is joined behind it.
		return nil, &invalidDocumentError{cause: err}
	}

	return getSubscriptionsFromOutlines(opmlDocument.Outlines, ""), nil
}

func getSubscriptionsFromOutlines(outlines opmlOutlineCollection, category string) []subcription {
	subscriptions := make([]subcription, 0, len(outlines))

	for _, outline := range outlines {
		if outline.IsSubscription() {
			subscriptions = append(subscriptions, subcription{
				Title:        outline.GetTitle(),
				FeedURL:      outline.FeedURL,
				SiteURL:      outline.GetSiteURL(),
				Description:  outline.Description,
				CategoryName: category,

				ScraperRules:                outline.ScraperRules,
				RewriteRules:                outline.RewriteRules,
				URLRewriteRules:             outline.URLRewriteRules,
				BlocklistRules:              outline.BlocklistRules,
				KeeplistRules:               outline.KeeplistRules,
				BlockFilterEntryRules:       outline.BlockFilterEntryRules,
				KeepFilterEntryRules:        outline.KeepFilterEntryRules,
				UserAgent:                   outline.UserAgent,
				Crawler:                     outline.Crawler,
				IgnoreHTTPCache:             outline.IgnoreHTTPCache,
				FetchViaProxy:               outline.FetchViaProxy,
				Disabled:                    outline.Disabled,
				NoMediaPlayer:               outline.NoMediaPlayer,
				HideGlobally:                outline.HideGlobally,
				AllowSelfSignedCertificates: outline.AllowSelfSignedCertificates,
				DisableHTTP2:                outline.DisableHTTP2,
				IgnoreEntryUpdates:          outline.IgnoreEntryUpdates,
			})
		} else if outline.Outlines.HasChildren() {
			subscriptions = append(subscriptions, getSubscriptionsFromOutlines(outline.Outlines, outline.GetTitle())...)
		}
	}
	return subscriptions
}
