package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Responses.
//
// # The error body is upstream's, and that is load-bearing
//
// Miniflux answers an error with `{"errorMessage": "..."}` and a status code.
// A client renders `errorMessage`; a body of any other shape reads as an empty
// error, which looks like a server that failed silently. So there is exactly one
// place that writes an error and it writes that shape.

// maxEntriesPerPage caps a page of entries when Options does not say otherwise.
const maxEntriesPerPage = model.MaxEntryLimit

// errorBody is upstream's error envelope.
type errorBody struct {
	ErrorMessage string `json:"errorMessage"`
}

// writeJSON writes a JSON body.
//
// The write happens through the framework's response writer so a compression
// middleware or a CORS wrapper sees it like any other response.
func (*Server) writeJSON(e *core.RequestEvent, status int, payload any) {
	e.Response.Header().Set("Content-Type", "application/json; charset=utf-8")
	e.Response.WriteHeader(status)

	if payload == nil {
		return
	}
	if err := json.NewEncoder(e.Response).Encode(payload); err != nil {
		// The status is already sent, so this cannot become an error response.
		// Saying so in the log is all that is left, and it must not panic.
		return
	}
}

// writeError writes upstream's error envelope.
func (s *Server) writeError(e *core.RequestEvent, status int, message string) {
	s.writeJSON(e, status, errorBody{ErrorMessage: message})
}

// writeStoreError maps a store failure onto a response.
//
// A record the caller may not read and a record that does not exist are the same
// answer on purpose — see `errNotFound`. Everything else is a 500, because it is
// the store's own failure and the caller did nothing wrong.
func (s *Server) writeStoreError(e *core.RequestEvent, err error) {
	if errors.Is(err, errNotFound) {
		s.writeError(e, http.StatusNotFound, "resource not found")
		return
	}
	s.writeError(e, http.StatusInternalServerError, "internal server error")
}

// decodeBody reads a JSON request body into the target.
func decodeBody(e *core.RequestEvent, target any) error {
	decoder := json.NewDecoder(e.Request.Body)
	// Unknown fields are IGNORED rather than refused: a Miniflux client is
	// written against upstream, and a field this port does not model must not
	// turn a working request into a 400.
	if err := decoder.Decode(target); err != nil {
		return errors.Wrap(err, "could not decode the request body")
	}
	return nil
}

// pathParam returns a `{name}` route parameter.
func pathParam(e *core.RequestEvent, name string) string {
	return e.Request.PathValue(name)
}

// queryInt reads an integer query parameter, with a default.
func queryInt(e *core.RequestEvent, name string, fallback int) int {
	raw := strings.TrimSpace(e.Request.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

// queryBool reads a boolean query parameter, with a default.
func queryBool(e *core.RequestEvent, name string, fallback bool) bool {
	raw := strings.ToLower(strings.TrimSpace(e.Request.URL.Query().Get(name)))
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// queryTime reads an RFC 3339 or Unix-seconds query parameter.
//
// Both spellings, because upstream accepts both: its own clients send
// Unix seconds and its documentation shows RFC 3339.
func queryTime(e *core.RequestEvent, name string) (time.Time, bool) {
	raw := strings.TrimSpace(e.Request.URL.Query().Get(name))
	if raw == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(seconds, 0).UTC(), true
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

// writeErrorLog records a failure that must not fail the request.
//
// The lines go to the STDLIB `slog.Default()`, not to `app.Logger()`: PocketBase's
// own logger writes into the `logs.db` table and never reaches stdout, while the
// stdlib one goes to stderr -> supervisord -> `/dev/stdout` -> `fly logs`, which
// is where an operator actually looks.
func (*Server) writeErrorLog(message string, keyValues ...string) {
	args := make([]any, 0, len(keyValues)+1)
	for _, value := range keyValues {
		args = append(args, value)
	}
	slog.Warn("miniflux api: "+message, args...)
}

// storeError writes the mapped error response and returns nil.
//
// A handler uses it as `return s.storeError(e, err)` because the error IS the
// response: there is nothing left to report upward, and returning it as well
// would make the framework answer a second time.
func (s *Server) storeError(e *core.RequestEvent, err error) error {
	s.writeStoreError(e, err)
	return nil
}

// apiError writes an explicit status and message and returns nil.
func (s *Server) apiError(e *core.RequestEvent, status int, message string) error {
	s.writeError(e, status, message)
	return nil
}
