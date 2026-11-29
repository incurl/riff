package flarum

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The request-cache middleware has two failure modes, and both are SILENT.
//
// # 1. A middleware that does not call e.Next()
//
// The hook chain is built by `Trigger`, which wires each handler to the next
// and then calls `event.Next()` ONCE. A handler that returns without calling
// it never runs the route's action \u2014 so the request answers 200 with an
// EMPTY BODY, and every route the middleware was bound to looks broken.
//
// The symptom reads as "the route is not registered", which is why the
// middleware lives next to a test that fails loudly.
//
// # 2. A middleware on the router GROUP
//
// A group middleware is inherited by every route registered on it, including
// the SPA's method-less catch-all. The forum's own JSON:API 404 then stops
// answering.
//
// Both are pinned here, because a regression in either is invisible in the
// forum's own tests \u2014 they were written before the middleware existed.

// TestRequestCache_TheMiddlewareRunsTheAction pins that the request-cache
// middleware does not swallow the route's action.
//
// A swallowed action answers 200 with an empty body: the status is right and
// the payload is gone, which is the shape of a "successful" request to
// everything that only checks the status.
func TestRequestCache_TheMiddlewareRunsTheAction(t *testing.T) {
	app, handler := newTestForum(t)

	discussionID, _ := seedDiscussion(t, app, "Cached", "Hello")

	recorder := do(t, handler, http.MethodGet, "/forum/api/discussions/"+discussionID, "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The body must carry the discussion, not be empty.
	assert.NotEmpty(t, recorder.Body.String(), "the action must have run: an empty body means the middleware swallowed it")
	assert.Contains(t, recorder.Body.String(), discussionID, "the body must carry the discussion")
}

// TestRequestCache_TheMiddlewareDoesNotBreakTheCatchAll pins that the
// middleware leaves the forum's JSON:API 404 in place.
//
// The unrouted path must answer 404 with a JSON:API error. A group-level
// middleware made it answer 200 with an empty body \u2014 the forum's own catch-
// all stopped winning the pattern match.
func TestRequestCache_TheMiddlewareDoesNotBreakTheCatchAll(t *testing.T) {
	_, handler := newTestForum(t)

	recorder := do(t, handler, http.MethodGet, "/forum/api/there-is-no-such-resource", "", nil)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())

	assert.Contains(t, recorder.Body.String(), "not_found", "the answer must be a JSON:API error: %s", recorder.Body.String())
}

// TestRequestCache_TheMiddlewareDoesNotBreakAuthentication pins that the
// middleware leaves the auth gate in place.
//
// An authenticated route without a session must still answer 401. The
// swallowed-action failure answered 200 with an empty body here too.
func TestRequestCache_TheMiddlewareDoesNotBreakAuthentication(t *testing.T) {
	_, handler := newTestForum(t)

	// The access-token list needs a session.
	recorder := do(t, handler, http.MethodGet, "/forum/api/access-tokens", "", nil)
	require.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
}
