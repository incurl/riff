package handler

import (
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/proxyrotator"
	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
)

// The one place a feed's HTTP identity is assembled.
//
// # Why this is shared rather than written out per call site
//
// The builder carries the SSRF GUARD — `AllowPrivateNetworks`,
// `AllowPrivateFeedProxy` — alongside the cosmetics (user agent, cookie,
// timeout). A second copy that forgot one of the two guards would be a
// vulnerability that reads as a working feature: the fetch succeeds, and it
// succeeded against `169.254.169.254`.
//
// It happened the other way round while this port was being written: the builder
// existed twice and upstream's guard was FAIL-OPEN, so every path meant "allow"
// until somebody noticed. One constructor means one answer.

// FeedHTTPIdentity is the per-feed half of the builder.
//
// It exists because the two callers hold different types — a stored `*model.Feed`
// on a refresh, a `*model.FeedCreationRequest` on a create — and both need the
// same twelve fields. Passing the identity rather than the struct keeps this
// package from caring which one it was handed.
type FeedHTTPIdentity struct {
	FeedURL                     string
	Username                    string
	Password                    string
	UserAgent                   string
	Cookie                      string
	ProxyURL                    string
	FetchViaProxy               bool
	AllowSelfSignedCertificates bool
	DisableHTTP2                bool
}

// IdentityFromFeed reads the identity out of a stored feed.
func IdentityFromFeed(feed *model.Feed) FeedHTTPIdentity {
	if feed == nil {
		return FeedHTTPIdentity{}
	}
	return FeedHTTPIdentity{
		FeedURL:                     feed.FeedURL,
		Username:                    feed.Username,
		Password:                    feed.Password,
		UserAgent:                   feed.UserAgent,
		Cookie:                      feed.Cookie,
		ProxyURL:                    feed.ProxyURL,
		FetchViaProxy:               feed.FetchViaProxy,
		AllowSelfSignedCertificates: feed.AllowSelfSignedCertificates,
		DisableHTTP2:                feed.DisableHTTP2,
	}
}

// IdentityFromCreationRequest reads the identity out of a create request.
func IdentityFromCreationRequest(request *model.FeedCreationRequest) FeedHTTPIdentity {
	if request == nil {
		return FeedHTTPIdentity{}
	}
	return FeedHTTPIdentity{
		FeedURL:                     request.FeedURL,
		Username:                    request.Username,
		Password:                    request.Password,
		UserAgent:                   request.UserAgent,
		Cookie:                      request.Cookie,
		ProxyURL:                    request.ProxyURL,
		FetchViaProxy:               request.FetchViaProxy,
		AllowSelfSignedCertificates: request.AllowSelfSignedCertificates,
		DisableHTTP2:                request.DisableHTTP2,
	}
}

// RequestBuilder assembles the HTTP client identity for one fetch.
//
// An EMPTY identity is a legitimate call: subscription discovery happens before a
// feed exists, so there is nothing per-feed to apply and the instance defaults are
// the correct ones — including the instance's SSRF policy, which is where that
// decision belongs.
func RequestBuilder(opts Options, identity FeedHTTPIdentity) *fetcher.RequestBuilder {
	return fetcher.NewRequestBuilder().
		AllowPrivateNetworks(opts.AllowPrivateNetworks).
		AllowPrivateFeedProxy(opts.AllowPrivateFeedProxy).
		WithUsernameAndPassword(identity.Username, identity.Password).
		WithUserAgent(identity.UserAgent, opts.HTTPClientUserAgent).
		WithCookie(identity.Cookie, identity.FeedURL).
		WithTimeout(opts.HTTPClientTimeout).
		WithProxyRotator(proxyrotator.ProxyRotatorInstance).
		WithCustomFeedProxyURL(identity.ProxyURL).
		WithCustomApplicationProxyURL(opts.HTTPClientProxyURL).
		UseCustomApplicationProxyURL(identity.FetchViaProxy).
		IgnoreTLSErrors(identity.AllowSelfSignedCertificates).
		DisableHTTP2(identity.DisableHTTP2)
}
