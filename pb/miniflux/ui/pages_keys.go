package ui

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"golang.org/x/crypto/bcrypt"

	"github.com/incurl/riff/internal/pattoken"
	"github.com/incurl/riff/pb/miniflux/model"
)

// The API-keys pages.
//
// # A key here is a personal access token
//
// Upstream keeps a key in a `users.api_key` column. This port has no such column:
// a key IS a `memos_pat_*` personal access token, the same kind the SPA's account
// settings mint, so one revocable credential covers every surface and the reader
// sees ONE list of credentials rather than two that can drift.
//
// The token is shown ONCE, on the page that created it: the row stores only its
// bcrypt digest, so a reader who loses it mints another.

// apiKey is one row of the keys page.
type apiKey struct {
	ID          string
	Description string
	CreatedAt   time.Time
	// LastUsedAt is a POINTER because the template tests it with `{{ if
	// .LastUsedAt }}` to choose between a timestamp and "never used". A zero
	// time.Time is a struct and therefore always TRUTHY in a Go template, so a
	// value type would render 0001-01-01 as a use.
	LastUsedAt *time.Time
}

// keysPageHandler renders the API-keys list.
func (s *Server) keysPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	return s.renderKeys(e, user, nil)
}

// renderKeys renders the list, optionally with the freshly created key.
func (s *Server) renderKeys(e *core.RequestEvent, user *model.User, created *createdAPIKey) error {
	keys, err := s.personalAccessTokens(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	view := s.newView(e, user)
	view.Set("menu", "settings")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("apiKeys", keys)
	if created != nil {
		view.Set("createdAPIKey", created)
	}

	return view.render("api_keys")
}

// createAPIKeyPageHandler renders the new-key form.
func (s *Server) createAPIKeyPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	view := s.newView(e, user)
	view.Set("menu", "settings")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("form", map[string]any{"Description": ""})

	return view.render("create_api_key")
}

// createdAPIKey is the one-time reveal.
type createdAPIKey struct {
	Description string
	Token       string
}

// saveAPIKeyHandler mints a key.
func (s *Server) saveAPIKeyHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	if !s.checkFormCSRF(e) {
		return s.renderKeysError(e, user, "invalid CSRF token", "")
	}

	description := strings.TrimSpace(e.Request.PostFormValue("description"))
	if description == "" {
		return s.renderKeysError(e, user, "The description is required.", "")
	}

	raw, err := newPersonalAccessToken()
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(raw), bcrypt.DefaultCost)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	collection, err := s.app.FindCollectionByNameOrId("personal_access_tokens")
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	record := core.NewRecord(collection)
	record.Set("user", user.ID)
	record.Set("description", description)
	record.Set("token_hash", string(hash))

	if err := s.app.Save(record); err != nil {
		return s.renderKeysError(e, user, err.Error(), description)
	}

	return s.renderKeys(e, user, &createdAPIKey{Description: description, Token: raw})
}

// deleteAPIKeyHandler revokes a key.
func (s *Server) deleteAPIKeyHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.redirectBack(e, "/keys")
	}

	record, err := s.app.FindRecordById("personal_access_tokens", pathValue(e, "keyID"))
	if err != nil {
		return e.NotFoundError("This key does not exist.", nil)
	}

	// A caller may revoke their OWN key and no other. The same answer for "not
	// yours" and "does not exist", so the response never confirms that somebody
	// else's key exists.
	if record.GetString("user") != user.ID {
		return e.NotFoundError("This key does not exist.", nil)
	}

	if err := s.app.Delete(record); err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	return e.Redirect(http.StatusFound, s.routePath("/keys"))
}

// renderKeysError re-renders a keys page with a message.
func (s *Server) renderKeysError(e *core.RequestEvent, user *model.User, message, description string) error {
	keys, err := s.personalAccessTokens(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	view := s.newView(e, user)
	view.Set("menu", "settings")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("apiKeys", keys)
	view.Set("form", map[string]any{"Description": description})

	if strings.Contains(strings.ToLower(message), "csrf") {
		return view.render("create_api_key")
	}

	view.Set("errorMessage", message)
	return view.render("create_api_key")
}

// personalAccessTokens lists a reader's keys.
//
// Filtered in Go rather than with a filter string: a filter is a grammar to
// escape, and an account's key list is small.
func (s *Server) personalAccessTokens(userID string) ([]apiKey, error) {
	records, err := s.app.FindAllRecords("personal_access_tokens")
	if err != nil {
		return nil, err
	}

	keys := make([]apiKey, 0, len(records))
	for _, record := range records {
		if record.GetString("user") != userID {
			continue
		}
		key := apiKey{
			ID:          record.Id,
			Description: record.GetString("description"),
			CreatedAt:   record.GetDateTime("created").Time(),
		}
		if used := record.GetDateTime("last_used_at").Time(); !used.IsZero() {
			key.LastUsedAt = &used
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// newPersonalAccessToken returns a fresh `memos_pat_*` token.
func newPersonalAccessToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return pattoken.Prefix + base64.RawURLEncoding.EncodeToString(buf), nil
}
