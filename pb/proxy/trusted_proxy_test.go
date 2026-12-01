package proxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/clientip"
)

// PocketBase's own trusted-proxy setting.
//
// The framework resolves the client address in `RealIP()` from
// `Settings.TrustedProxy.Headers`, and that answer reaches the framework's
// rate limiter, the activity log and the superuser IP allow-list.
//
// Left unset, every caller behind a reverse proxy resolves to the proxy's
// address: one shared bucket for the whole internet, and a log that names
// the proxy instead of the client.

// TestApplyTrustedProxy_TheHeadersAreWritten pins that PocketBase's own
// trusted-proxy setting is filled from the same configuration.
//
// It is written from the SAME configuration the resolver reads, so the
// framework and riff cannot disagree about which headers carry the
// client's address.
func TestApplyTrustedProxy_TheHeadersAreWritten(t *testing.T) {
	app := newTestApp(t)

	require.NoError(t, clientip.ApplyTrustedProxy(app, nil))

	settings := app.Settings()
	assert.Equal(t, []string{"X-Forwarded-For", "X-Real-Ip"}, settings.TrustedProxy.Headers,
		"the framework must read the headers the resolver reads")
}

// TestApplyTrustedProxy_ALiveConfigurationIsAuthoritative pins that a
// configuration set in the dashboard is not overwritten.
//
// The values are visible in PocketBase's own dashboard and may have been
// changed there.
func TestApplyTrustedProxy_ALiveConfigurationIsAuthoritative(t *testing.T) {
	app := newTestApp(t)

	settings, err := app.Settings().Clone()
	require.NoError(t, err)
	settings.TrustedProxy.Headers = []string{"Cf-Connecting-Ip"}
	require.NoError(t, app.Save(settings))

	require.NoError(t, clientip.ApplyTrustedProxy(app, nil))

	assert.Equal(t, []string{"Cf-Connecting-Ip"}, app.Settings().TrustedProxy.Headers,
		"a live configuration must not be overwritten")
}
