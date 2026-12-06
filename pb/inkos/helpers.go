package inkos

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"unicode"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// maxBodyBytes bounds a request body.
//
// It is deliberately generous: a delta is small, but a future chapter import is
// not, and the ceiling exists to stop an unbounded read rather than to constrain
// normal use.
const maxBodyBytes = 8 << 20

// requireOwner resolves the PocketBase account behind a request.
//
// # One credential kind, no second auth system
//
// The caller is whatever PocketBase's own auth middleware resolved: a bearer token
// (an auth token or a `memos_pat_*` personal access token), or a session cookie.
// This module never parses a credential itself, and there is no InkOS-side user
// table — a book belongs to a `users` record.
func requireOwner(e *core.RequestEvent) (*core.Record, error) {
	if e.Auth == nil {
		return nil, e.UnauthorizedError("authentication is required", nil)
	}

	// A superuser is not a `users` record, so it cannot own a book. That is
	// deliberate: ownership is a relation to `users`, and letting the superuser
	// stand in for every account would make "the owner" ambiguous.
	if e.Auth.Collection().Name != "users" {
		return nil, e.ForbiddenError("a book belongs to a user account", nil)
	}

	return e.Auth, nil
}

// loadOwnedBook resolves a book the caller owns.
//
// A book belonging to somebody else answers 404, not 403: a 403 would confirm that
// the id exists, which turns the endpoint into a probe for other accounts' books.
func (m *Module) loadOwnedBook(e *core.RequestEvent, ownerID, bookID string) (*core.Record, error) {
	trimmed := strings.TrimSpace(bookID)
	if trimmed == "" {
		return nil, e.NotFoundError("this book does not exist", nil)
	}

	record, err := m.app.FindFirstRecordByFilter(
		collectionBooks,
		"id = {:id} && owner = {:owner}",
		map[string]any{"id": trimmed, "owner": ownerID},
	)
	if err != nil || record == nil {
		return nil, e.NotFoundError("this book does not exist", nil)
	}

	return record, nil
}

// discardBook deletes a registry row whose folder could not be initialised.
func (m *Module) discardBook(record *core.Record) {
	if err := m.app.Delete(record); err != nil {
		slog.Error("inkos: could not roll back the book row", slog.String("book", record.Id), slog.Any("error", err))
	}
}

// decodeBody reads a JSON body with a size ceiling.
func decodeBody(request *http.Request, dst any) error {
	if request.Body == nil {
		return pkgerrors.Errorf("inkos: the request has no body")
	}

	limited := io.LimitReader(request.Body, maxBodyBytes)
	decoder := json.NewDecoder(limited)

	if err := decoder.Decode(dst); err != nil {
		return pkgerrors.Wrap(err, "inkos: invalid JSON")
	}

	return nil
}

// pathParam reads a path variable.
func pathParam(e *core.RequestEvent, name string) string {
	return e.Request.PathValue(name)
}

// bookSummary renders a book row for the API.
//
// It never includes the state itself: the row does not hold any.
func bookSummary(record *core.Record) map[string]any {
	return map[string]any{
		"id":                 record.Id,
		"title":              record.GetString("title"),
		"slug":               record.GetString("slug"),
		"language":           record.GetString("language"),
		"status":             record.GetString("status"),
		"target_chapters":    record.GetInt("target_chapters"),
		"chapter_word_count": record.GetInt("chapter_word_count"),
		"created":            record.GetString("created"),
		"updated":            record.GetString("updated"),
	}
}

// slugify reduces a title to a folder-safe token.
//
// The slug is DISPLAY metadata: the folder name is the record id, so a slug can be
// changed later without moving a book on disk (which would break an author's git
// remote).
func slugify(value string) string {
	var builder strings.Builder

	lastDash := true
	for _, char := range strings.ToLower(strings.TrimSpace(value)) {
		switch {
		case unicode.IsLetter(char) || unicode.IsDigit(char):
			builder.WriteRune(char)
			lastDash = false
		case !lastDash:
			builder.WriteByte('-')
			lastDash = true
		default:
			// A repeated separator, or a leading one: drop it.
		}
	}

	return strings.Trim(builder.String(), "-")
}
