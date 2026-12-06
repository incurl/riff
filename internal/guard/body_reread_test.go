package guard_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/guard"
)

// TestWrapBody_ForwardsTheRereadContract pins the fix.
//
// PocketBase reads a request body TWICE — the handler binds it, and then
// `RequestInfo` binds it again to build the `@request.*` filter context — and the
// router makes that possible with a `RereadableReadCloser` whose `Reread()` the
// framework calls after decoding.
//
// The guard's wrapper EMBEDDED `io.ReadCloser`, so it hid the wrapped reader's
// `Reread()` method. The framework's `e.Request.Body.(Rereader)` assertion failed,
// the body was never rewound, and the second read got `io.EOF` — a plain error,
// which PocketBase's router renders as a generic 400 with no log line.
//
// The visible symptom was the superuser login:
//
//	POST /api/collections/_superusers/auth-with-password
//	400 {"data":{},"message":"Something went wrong while processing your request.","status":400}
//
// which reads as "the administrator's password is wrong" and is not.
func TestWrapBody_ForwardsTheRereadContract(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/collections/_superusers/auth-with-password",
		strings.NewReader(`{"identity":"admin@example.com","password":"passw0rd!"}`))
	request.Header.Set("Content-Type", "application/json")

	// The router's wrapper, as tools/router/router.go does it.
	body := &router.RereadableReadCloser{ReadCloser: io.NopCloser(strings.NewReader(
		`{"identity":"admin@example.com","password":"passw0rd!"}`))}
	request.Body = body

	guard.WrapBody(request, 1024*1024)

	// The wrapper must still satisfy the framework's Rereader interface.
	_, rereadable := request.Body.(interface{ Reread() })
	assert.True(t, rereadable, "the guard's wrapper must forward the Reread contract")

	// Read it, as the password handler does.
	first := make([]byte, 256)
	n, err := request.Body.Read(first)
	require.NoError(t, err)
	require.Equal(t, len(`{"identity":"admin@example.com","password":"passw0rd!"}`), n)

	// The framework rewinds after decoding.
	request.Body.(interface{ Reread() }).Reread()

	// And reads it again, as RequestInfo does.
	second := make([]byte, 256)
	n2, err2 := request.Body.Read(second)
	require.NoError(t, err2, "the second read must not be EOF")
	assert.Equal(t, `{"identity":"admin@example.com","password":"passw0rd!"}`, string(second[:n2]))
}

// TestWrapBody_ARereadOnAPlainBodyIsANoOp pins the other half.
//
// A body that was never rereadable must stay harmless: the call is a no-op, not
// a panic.
func TestWrapBody_ARereadOnAPlainBodyIsANoOp(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("hello"))
	guard.WrapBody(request, 1024*1024)

	assert.NotPanics(t, func() {
		request.Body.(interface{ Reread() }).Reread()
	})

	buf := make([]byte, 8)
	n, err := request.Body.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(buf[:n]))
}
