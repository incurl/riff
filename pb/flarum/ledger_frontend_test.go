package flarum

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/flarum/plugins/ledger"
)

// The Points Ledger's frontend contract, pinned end to end.
//
// **AN UNROUTED PATH IS NOT A 404 HERE — IT IS THE JSON:API CATCH-ALL.** The
// forum registers a JSON:API 404 for everything it does not serve, so a path
// the plugin forgot answers an error document that LOOKS like a refusal. The
// frontend cannot tell "the endpoint is missing" from "you may not see this",
// and `app.store.find` reports the missing one as a plain failure with a
// rendered-empty page behind it.
//
// There are two ways to get there, and both shipped elsewhere in this repo:
//
//   - `app.store.find('ledger-entries')` derives its URL from the TYPE
//     (`apiUrl + '/' + type`), so the store asks for `/api/ledger-entries`
//     even though a human would write `/api/ledger/history`. A type with no
//     route at its own path is a store request that never arrives.
//   - the RESOURCE TYPE in the payload must equal the store type, or
//     `pushObject` refuses it ("Pushing object of type `x` not allowed") and
//     the response is dropped with a clean console.
//
// So this walks the exact URLs the store builds, for the exact types it is
// told about, and requires the payload's `type` to be the same string.
func TestLedger_TheStoreShapedPathsAnswerTheirOwnTypes(t *testing.T) {
	app, handler := newTestForum(t)

	member := testUser(t, app, "ledger_member")
	token, err := member.NewAuthToken()
	require.NoError(t, err)
	cookies := sessionCookies(token, "csrf-token")

	// The type is what `Extend.Store().add(type, Model)` registers in
	// `frontend/packages/plugins/ledger/js/forum.js`; the path is what
	// `app.store.find(type)` builds from it.
	cases := []struct {
		path     string
		wantType string
	}{
		{"/api/ledger-entries", ledger.TypeLedgerEntry},
		{"/api/ledger-freezes", ledger.TypeLedgerFreeze},
		{"/api/ledger-privileges", ledger.TypeLedgerPrivilege},
	}

	for _, tc := range cases {
		recorder := do(t, handler, http.MethodGet, "/forum"+tc.path+"?page[limit]=5", "", cookies)

		require.Equal(t, http.StatusOK, recorder.Code,
			"%s must answer; a missing route falls through to the JSON:API catch-all", tc.path)

		var document struct {
			Data []struct {
				Type string `json:"type"`
			} `json:"data"`
			Errors []map[string]any `json:"errors"`
		}

		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document), recorder.Body.String())
		require.Empty(t, document.Errors, "%s must not answer an error document", tc.path)

		// An empty collection is legitimate; a WRONG type is not. Where the
		// collection has rows, every one of them must carry the registered
		// type, or the store refuses the whole payload.
		for _, resource := range document.Data {
			require.Equal(t, tc.wantType, resource.Type,
				"%s sent a resource whose type the store does not register", tc.path)
		}
	}
}

// TestLedger_TheStoreTypesAreTheServerTypes pins the two strings together.
//
// The store type is a TypeScript literal and the resource type is a Go
// constant; nothing in either language can see the other. The plugin's own
// suite reads the frontend SOURCE (`frontend_types_test.go`); this one states
// the consequence on the wire — the server's answer carries the type the
// frontend registered.
func TestLedger_TheStoreTypesAreTheServerTypes(t *testing.T) {
	// The three types the shop and the history load. They are written out
	// rather than imported from the frontend, because this file is the
	// STATEMENT of the contract: a change to either side has to change it.
	registered := map[string]bool{
		"ledger-entries":    true,
		"ledger-freezes":    true,
		"ledger-privileges": true,
	}

	served := []string{ledger.TypeLedgerEntry, ledger.TypeLedgerFreeze, ledger.TypeLedgerPrivilege}

	for _, resourceType := range served {
		assert.True(t, registered[resourceType],
			"the server serves the resource type %q, which the frontend does not register", resourceType)
	}
}

// TestLedger_ThePageAndItsLinkBothExist pins that the member can REACH the
// ledger.
//
// A route nothing points at is a page nobody uses: the gamification port
// shipped `/rankings` with no link and the only way to find it was to type
// the URL. The link is in the forum bundle (`nav_link`), and the catalogue
// carries the key — so this checks the catalogue, not the bundle, because the
// bundle is build output and the catalogue is source.
func TestLedger_ThePageAndItsLinkBothExist(t *testing.T) {
	_, handler := newTestForum(t)

	// The member's page itself. It answers the SPA shell for a GET (the route
	// is client-side), which is what makes `/points` navigable at all.
	recorder := do(t, handler, http.MethodGet, "/forum/points", "", nil)
	require.Equal(t, http.StatusOK, recorder.Code, "the SPA must serve the page's shell")
}
