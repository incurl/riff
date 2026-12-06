// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package rssbridge

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/incurl/riff/pb/miniflux/reader/fetcher"
)

// testToken is a value that must never reach a log line or an error message.
const testToken = "secret-token"

// bridgeBuilder returns a builder that may reach the loopback test server.
//
// The guard is FAIL-CLOSED here, as everywhere in this port: a builder with no
// options could not reach 127.0.0.1, so every test that expects a real answer
// has to opt in explicitly. That is the opposite of upstream's default, where
// an unset `config.Opts` means "allow".
func bridgeBuilder(t *testing.T) *fetcher.RequestBuilder {
	t.Helper()
	return fetcher.NewRequestBuilder().
		AllowPrivateNetworks(true).
		WithTimeout(5 * time.Second)
}

// captureDebugLogs redirects the default slog logger into a buffer.
func captureDebugLogs(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buffer bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buffer, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	return &buffer
}

// TestDetectBridges_SendsTheQueryAndAppendsTheToken pins the request shape and
// the URL rewriting upstream does.
func TestDetectBridges_SendsTheQueryAndAppendsTheToken(t *testing.T) {
	logs := captureDebugLogs(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if got := query.Get("token"); got != testToken {
			t.Errorf("expected token %q, got %q", testToken, got)
		}
		if got := query.Get("action"); got != "findfeed" {
			t.Errorf("expected action %q, got %q", "findfeed", got)
		}
		if got := query.Get("format"); got != "atom" {
			t.Errorf("expected format %q, got %q", "atom", got)
		}
		if got := query.Get("url"); got != "https://example.org/" {
			t.Errorf("expected the site URL to be forwarded, got %q", got)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"url":"./?action=display&bridge=Example&format=Atom","bridgeMeta":{"name":"Example"}}]`))
	}))
	defer server.Close()

	bridges, err := DetectBridges(bridgeBuilder(t), 1<<20, server.URL+"/", testToken, "https://example.org/")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(bridges) != 1 {
		t.Fatalf("expected 1 bridge, got %d", len(bridges))
	}

	// "./" is relative to the BRIDGE, not to the site.
	expected := server.URL + "/?action=display&bridge=Example&format=Atom&token=" + testToken
	if bridges[0].URL != expected {
		t.Errorf("expected bridge URL %q, got %q", expected, bridges[0].URL)
	}

	if bridges[0].BridgeMeta.Name != "Example" {
		t.Errorf("the bridge name is the subscription title, got %q", bridges[0].BridgeMeta.Name)
	}

	if logs.Len() == 0 {
		t.Fatal("expected debug logs to be written")
	}

	if strings.Contains(logs.String(), testToken) {
		t.Errorf("the bridge token must not be logged, got:\n%s", logs.String())
	}
}

// TestDetectBridges_RedactsTheTokenInARequestError pins that a failure does not
// leak the credential through the error the operator sees.
func TestDetectBridges_RedactsTheTokenInARequestError(t *testing.T) {
	logs := captureDebugLogs(t)

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serverURL := server.URL
	server.Close()

	_, err := DetectBridges(bridgeBuilder(t), 1<<20, serverURL+"/", testToken, "https://example.org/")
	if err == nil {
		t.Fatal("expected an error from a closed bridge")
	}

	if strings.Contains(err.Error(), testToken) {
		t.Errorf("the error must not carry the token, got %q", err)
	}
	if !strings.Contains(err.Error(), "token=xxxxx") {
		t.Errorf("the error should carry the REDACTED token, got %q", err)
	}
	if strings.Contains(logs.String(), testToken) {
		t.Errorf("the logs must not carry the token, got:\n%s", logs.String())
	}
}

// TestDetectBridges_A404MeansNoBridges pins the distinction the caller relies
// on: a bridge that does not know a site is not a broken bridge.
func TestDetectBridges_A404MeansNoBridges(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	bridges, err := DetectBridges(bridgeBuilder(t), 1<<20, server.URL+"/", "", "https://example.org/")
	if err != nil {
		t.Fatalf("a 404 is not an error, got %v", err)
	}
	if len(bridges) != 0 {
		t.Errorf("expected no bridges, got %d", len(bridges))
	}
}

// TestDetectBridges_AnErrorStatusIsAnError is the other half of that pair: a
// bridge that ANSWERS and fails must not read as "this site has no feed".
func TestDetectBridges_AnErrorStatusIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	if _, err := DetectBridges(bridgeBuilder(t), 1<<20, server.URL+"/", "", "https://example.org/"); err == nil {
		t.Fatal("expected an error from a 500")
	}
}

// TestDetectBridges_ANonJSONAnswerIsAnError pins that a proxy's HTML error page
// is reported rather than silently read as zero bridges.
func TestDetectBridges_ANonJSONAnswerIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>Not found</body></html>"))
	}))
	defer server.Close()

	if _, err := DetectBridges(bridgeBuilder(t), 1<<20, server.URL+"/", "", "https://example.org/"); err == nil {
		t.Fatal("expected an error from an HTML answer")
	}
}

// TestDetectBridges_TheGuardRefusesAPrivateBridge pins that the bridge request
// carries the same SSRF policy as every other fetch.
//
// The bridge URL is operator-configured rather than attacker-supplied, but the
// client is the shared one: a request built here that bypassed the guard would
// be the single place in the module that reaches the metadata endpoint.
func TestDetectBridges_TheGuardRefusesAPrivateBridge(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	builder := fetcher.NewRequestBuilder().WithTimeout(5 * time.Second) // guard ON (the zero value)

	_, err := DetectBridges(builder, 1<<20, server.URL+"/", "", "https://example.org/")
	if err == nil {
		t.Fatal("a loopback bridge must be refused while private networks are blocked")
	}
	if !strings.Contains(err.Error(), "private") && !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("the refusal should name the reason, got %q", err)
	}
}
