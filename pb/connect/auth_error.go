package connect

import (
	"context"
	"net/http"

	"connectrpc.com/connect/v2"

	"github.com/incurl/riff/pb/auth"
)

// authError maps a session-minting failure onto a Connect error.
//
// The mapping is the one the Memos clients expect:
//
//   - a failed authentication is UNAUTHENTICATED, so the client treats it
//     as "wrong credentials" and offers the form again;
//   - an account that may not sign in right now (the auth rule refuses
//     it, the superuser IP is not allowed, a second factor is required)
//     is PERMISSION_DENIED — the credentials were RIGHT and the ACCOUNT is
//     not allowed, which is a different thing for a reader to be told;
//   - a server-side failure is INTERNAL.
func authError(err error) error {
	var authErr *auth.Error
	if !asAuthError(err, &authErr) {
		return connect.NewError(connect.CodeInternal, err.Error())
	}

	switch authErr.Code {
	case auth.CodeFailed:
		return connect.NewError(connect.CodeUnauthenticated, authErr.Message)
	case auth.CodeForbidden, auth.CodeMFARequired:
		return connect.NewError(connect.CodePermissionDenied, authErr.Message)
	default:
		return connect.NewError(connect.CodeInternal, authErr.Message)
	}
}

// asAuthError unwraps err into an *auth.Error.
func asAuthError(err error, target **auth.Error) bool {
	for err != nil {
		if typed, ok := err.(*auth.Error); ok {
			*target = typed
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}

// httpRequestFromContext rebuilds a minimal HTTP request from the context
// the Connect interceptor filled in.
//
// The Connect handlers do not see the original `*http.Request` — the
// protocol is not HTTP-shaped on the wire — but the session minting needs
// two things from it: the HEADERS (the user agent, which the login origin
// is keyed on) and the method.
//
// The returned request is a SYNTHESIS: it carries the headers and a POST
// method, and nothing else. It is never served and never read for
// anything but those two fields.
func httpRequestFromContext(ctx context.Context) *http.Request {
	headers := RequestHeadersFromContext(ctx)
	if headers == nil {
		return nil
	}

	request, err := http.NewRequest(http.MethodPost, "/", nil)
	if err != nil {
		return nil
	}

	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}

	return request
}
