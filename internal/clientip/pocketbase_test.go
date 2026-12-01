package clientip

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The client address.
//
// A request that arrives through a reverse proxy has two addresses: the
// peer (the proxy) and the client (in a forwarding header). Every rate
// limit, every session record and every activity-log row needs the
// CLIENT's — because the peer is the same for every caller behind the
// proxy.
//
// Reading the forwarding header unconditionally is not a solution: a
// client that sends its own `X-Forwarded-For` chooses the bucket it is
// counted in, so the limiter protects nothing.

// event builds a request event with the given peer and headers.
func event(remoteAddr string, header http.Header) *core.RequestEvent {
	if header == nil {
		header = http.Header{}
	}
	request := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	request.RemoteAddr = remoteAddr
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return &core.RequestEvent{Request: request}
}

// TestClientIP_AnUntrustedPeerIgnoresTheForwardedHeader pins that a
// client cannot choose its own address.
//
// This is the property the whole design exists for: a forged header gives
// every request a fresh bucket, and the limiter would protect nothing.
func TestClientIP_AnUntrustedPeerIgnoresTheForwardedHeader(t *testing.T) {
	require.NoError(t, Configure([]string{"none"}))
	t.Cleanup(func() { _ = Configure(nil) })

	e := event("203.0.113.5:4321", http.Header{
		"X-Forwarded-For": []string{"198.51.100.1"},
	})

	assert.Equal(t, "203.0.113.5", ClientIP(e),
		"a peer that is not a trusted proxy must be the client")
}

// TestClientIP_ATrustedProxyIsBypassed pins that a trusted proxy's
// forwarding header IS read.
//
// Behind caddy every request arrives from the proxy's address, so a
// resolver that ignored the header would put the whole internet into one
// bucket — which is what `RIFF_RATE_LIMIT` was documented as unsafe
// behind.
func TestClientIP_ATrustedProxyIsBypassed(t *testing.T) {
	require.NoError(t, Configure(nil))
	t.Cleanup(func() { _ = Configure(nil) })

	e := event("172.18.0.2:80", http.Header{
		"X-Forwarded-For": []string{"198.51.100.1"},
	})

	assert.Equal(t, "198.51.100.1", ClientIP(e),
		"a trusted proxy's forwarding header must be read")
}

// TestClientIP_TheRightmostUntrustedEntryWins pins the chain walk.
//
// The rightmost entry was appended by the nearest proxy, so a client that
// prepends its own entry is to the LEFT of the proxy's and is ignored.
func TestClientIP_TheRightmostUntrustedEntryWins(t *testing.T) {
	require.NoError(t, Configure(nil))
	t.Cleanup(func() { _ = Configure(nil) })

	e := event("127.0.0.1:80", http.Header{
		"X-Forwarded-For": []string{"1.2.3.4, 198.51.100.1"},
	})

	assert.Equal(t, "198.51.100.1", ClientIP(e),
		"the rightmost untrusted entry is the client")
}

// TestClientIP_TheDefaultIsPrivate pins the default trusted-proxy set.
//
// The default is "private", which covers the common self-host layout — a
// reverse proxy on the same host or on the container network — without
// trusting the public internet.
func TestClientIP_TheDefaultIsPrivate(t *testing.T) {
	require.NoError(t, Configure(nil))
	t.Cleanup(func() { _ = Configure(nil) })

	// A private peer is trusted.
	e := event("172.18.0.2:80", http.Header{
		"X-Forwarded-For": []string{"198.51.100.1"},
	})
	assert.Equal(t, "198.51.100.1", ClientIP(e))

	// A public peer is not.
	e = event("203.0.113.5:4321", http.Header{
		"X-Forwarded-For": []string{"198.51.100.1"},
	})
	assert.Equal(t, "203.0.113.5", ClientIP(e))
}

// TestClientIP_TheSameAnswerOnEverySurface pins that the resolver is ONE
// resolver.
//
// Two surfaces that report two different clients for the same request is
// the failure this package exists to prevent: a rate limit keyed on one
// answer and a log line keyed on the other.
func TestClientIP_TheSameAnswerOnEverySurface(t *testing.T) {
	require.NoError(t, Configure(nil))
	t.Cleanup(func() { _ = Configure(nil) })

	header := http.Header{"X-Forwarded-For": []string{"198.51.100.1"}}
	e := event("172.18.0.2:80", header)

	assert.Equal(t, ClientIP(e), ClientIPFromHTTP(e.Request),
		"the event and the plain request must answer alike")
}

// TestClientIP_ANilEventAnswersEmpty pins that the resolver never panics
// on a bare event.
//
// A test's bare event and a UNIX socket both have no address, and a
// guess is a bucket every such caller shares.
func TestClientIP_ANilEventAnswersEmpty(t *testing.T) {
	assert.Equal(t, "", ClientIP(nil))
	assert.Equal(t, "", ClientIPFromHTTP(nil))
}

// TestConfigure_AnInvalidConfigurationIsAFailure pins that a mistyped
// configuration is refused rather than silently defaulted.
//
// The default trusts every peer on the private network, so an operator
// who listed their real proxy and mistyped it would get the opposite of
// what they asked for.
func TestConfigure_AnInvalidConfigurationIsAFailure(t *testing.T) {
	err := Configure([]string{"proxy.internal"})
	require.Error(t, err, "a mistyped trusted-proxy configuration must be refused")
}

// TestTrustedProxyHeaders_NoneTrustsNoHeader pins that "none" means no
// header is read.
//
// A header read unconditionally is a header a client can forge.
func TestTrustedProxyHeaders_NoneTrustsNoHeader(t *testing.T) {
	assert.Nil(t, TrustedProxyHeaders([]string{"none"}))
	assert.Nil(t, TrustedProxyHeaders([]string{"203.0.113.0/24, none"}))
}

// TestTrustedProxyHeaders_TheDefaultReadsTheForwardingHeaders pins the
// default.
func TestTrustedProxyHeaders_TheDefaultReadsTheForwardingHeaders(t *testing.T) {
	assert.Equal(t, []string{"X-Forwarded-For", "X-Real-Ip"}, TrustedProxyHeaders(nil))
	assert.Equal(t, []string{"X-Forwarded-For", "X-Real-Ip"}, TrustedProxyHeaders([]string{"private"}))
}
