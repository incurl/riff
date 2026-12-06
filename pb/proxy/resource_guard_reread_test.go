package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/guard"
)

// TestResourceGuard_ABodyThatIsReadTwiceStillIs pins the fix.
//
// PocketBase reads a request body TWICE: the handler binds it, and then
// `RequestInfo` binds it again to build the `@request.*` filter context. The
// router makes that possible with a `RereadableReadCloser` whose `Reread()` the
// framework calls after decoding.
//
// The guard's wrapper EMBEDDED `io.ReadCloser`, so it HID the wrapped reader's
// `Reread()` method. The framework's `e.Request.Body.(Rereader)` assertion failed,
// the body was never rewound, and the second read got `io.EOF`.
//
// `io.EOF` is a plain error, and PocketBase's router renders a plain error as
//
//	{"data":{},"message":"Something went wrong while processing your request.","status":400}
//
// with NO log line (tools/router/router.go::ErrorHandler writes the response and
// returns). So the guard broke every request whose body is read twice, and the
// only symptom was a generic 400 with nothing to explain it.
//
// The superuser login was the visible case:
//
//	POST /api/collections/_superusers/auth-with-password
//	400 {"data":{},"message":"Something went wrong while processing your request.","status":400}
//
// which reads as "the administrator's password is wrong" and is not.
func TestResourceGuard_ABodyThatIsReadTwiceStillIs(t *testing.T) {
	app := newTestApp(t)
	guard.Configure(guard.Bounds{MaxBodyBytes: 4096, MaxBodyBytesUpload: 4096})
	guard.ResetLedger()
	t.Cleanup(func() {
		guard.Configure(guard.Defaults())
		guard.ResetLedger()
	})

	const payload = `{"identity":"admin@example.com","password":"passw0rd!"}`

	r := newGuardRouter(app)
	r.Bind(ResourceGuard())
	r.POST("/api/collections/_superusers/auth-with-password", func(e *core.RequestEvent) error {
		// The FIRST read: the handler binds the body.
		form := &struct {
			Identity string `form:"identity" json:"identity"`
			Password string `form:"password" json:"password"`
		}{}
		require.NoError(t, e.BindBody(form))
		require.Equal(t, "admin@example.com", form.Identity)

		// The SECOND read: RequestInfo binds it again for the filter context.
		info, err := e.RequestInfo()
		require.NoError(t, err, "the second read must not fail")
		require.NotNil(t, info)
		require.Equal(t, "admin@example.com", info.Body["identity"])

		return e.String(http.StatusOK, "ok")
	})

	mux, err := r.BuildMux()
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/collections/_superusers/auth-with-password",
		strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// TestResourceGuard_TheBodyWrapperForwardsReread pins the contract directly.
//
// The wrapper must satisfy the framework's Rereader interface even when the
// reader it wraps cannot rewind, because the framework's type assertion is what
// decides whether a rewind happens at all.
func TestResourceGuard_TheBodyWrapperForwardsReread(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("hello"))
	guard.WrapBody(request, 4096)

	_, rereadable := request.Body.(interface{ Reread() })
	assert.True(t, rereadable, "the wrapper must forward the Reread contract")

	// A body that cannot rewind must not panic.
	assert.NotPanics(t, func() { request.Body.(interface{ Reread() }).Reread() })

	buf := make([]byte, 8)
	n, err := request.Body.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(buf[:n]))

	// And the real framework wrapper IS rewound through the guard.
	request2 := httptest.NewRequest(http.MethodPost, "/x", nil)
	request2.Body = &router.RereadableReadCloser{ReadCloser: io.NopCloser(strings.NewReader("replayed"))}
	guard.WrapBody(request2, 4096)

	first := make([]byte, 16)
	_, err = request2.Body.Read(first)
	require.NoError(t, err)

	request2.Body.(interface{ Reread() }).Reread()

	second := make([]byte, 16)
	n2, err2 := request2.Body.Read(second)
	require.NoError(t, err2, "the second read must not be EOF")
	assert.Equal(t, "replayed", string(second[:n2]))
}
