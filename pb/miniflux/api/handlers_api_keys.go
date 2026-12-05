package api

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"golang.org/x/crypto/bcrypt"

	"github.com/incurl/riff/internal/pattoken"
)

// The API-key endpoints.
//
// # A key here is a personal access token
//
// Upstream stores the key in a `users.api_key` column and accepts it on
// `X-Auth-Token`. This port has no such column: a key is a PERSONAL ACCESS TOKEN,
// the same kind the account settings page mints, so one revocable credential
// covers every surface instead of a second kind of secret that only this API
// understands — and `X-Auth-Token` is accepted by the auth gate, so a Miniflux
// client that was given one of these works without knowing the difference.

// apiKeyResponse is one key on the wire.
//
// `token` is present ONLY in the create response: the row stores its bcrypt
// digest, so a client that loses it has to mint another.
type apiKeyResponse struct {
	ID          string    `json:"id"`
	Description string    `json:"description"`
	Token       string    `json:"token,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// createAPIKeyHandler serves `POST /v1/api-keys`.
func (s *Server) createAPIKeyHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	var body struct {
		Description string `json:"description"`
	}
	// The body is optional: a client that sends nothing still gets a key, with a
	// default description.
	_ = decodeBody(e, &body)

	raw, err := newAPIToken()
	if err != nil {
		return s.apiError(e, http.StatusInternalServerError, "could not generate the token")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.DefaultCost)
	if err != nil {
		return s.apiError(e, http.StatusInternalServerError, "could not hash the token")
	}

	collection, err := s.app.FindCollectionByNameOrId("personal_access_tokens")
	if err != nil {
		return s.storeError(e, err)
	}

	description := strings.TrimSpace(body.Description)
	if description == "" {
		description = "Miniflux API key"
	}

	record := core.NewRecord(collection)
	record.Set("user", c.userID())
	record.Set("description", description)
	record.Set("token_hash", string(hash))

	if err := s.app.Save(record); err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusCreated, apiKeyResponse{
		ID:          record.Id,
		Description: description,
		Token:       raw,
		CreatedAt:   record.GetDateTime("created").Time(),
	})
	return nil
}

// listAPIKeysHandler serves `GET /v1/api-keys`.
func (s *Server) listAPIKeysHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	records, err := s.app.FindAllRecords("personal_access_tokens")
	if err != nil {
		return s.storeError(e, err)
	}

	// Filtered in Go rather than with a filter string: a filter is a grammar to
	// escape, and an account's key list is small.
	keys := make([]apiKeyResponse, 0, len(records))
	for _, record := range records {
		if record.GetString("user") != c.userID() {
			continue
		}
		keys = append(keys, apiKeyResponse{
			ID:          record.Id,
			Description: record.GetString("description"),
			CreatedAt:   record.GetDateTime("created").Time(),
		})
	}

	s.writeJSON(e, http.StatusOK, keys)
	return nil
}

// deleteAPIKeyHandler serves `DELETE /v1/api-keys/{apiKeyID}`.
func (s *Server) deleteAPIKeyHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	record, err := s.app.FindRecordById("personal_access_tokens", pathParam(e, "apiKeyID"))
	if err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	// A caller may revoke their OWN key and no other. The same answer for "not
	// yours" and "does not exist", so the response never confirms that somebody
	// else's key exists.
	if record.GetString("user") != c.userID() {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	if err := s.app.Delete(record); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// newAPIToken returns a fresh `memos_pat_*` token.
//
// The prefix comes from `internal/pattoken`, so a token minted here is recognised
// by the READ side without a second format to keep in step.
func newAPIToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return pattoken.Prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}
