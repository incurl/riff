package ui

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/handler"
	"github.com/incurl/riff/pb/miniflux/reader/readingtime"
)

// The two buttons on the entry page that fetch or save beside it: the scraper
// ("Fetch original content") and the podcast player's playback position.
//
// Both answer JSON rather than redirecting, because the page's script reads the
// response body: the scraper replaces `.entry-content` in place, and a redirect
// would be followed by `fetch` and handed back as HTML the script then parses as
// JSON.

// fetchContentResponse is what the scraper button reads.
//
// The field names are the SCRIPT'S, and one of them is snake_case: `app.js`
// reads `data.content` and `data.reading_time`, and it only replaces the article
// when BOTH are present. A response carrying one of them renders nothing, which
// looks like a button that did nothing.
type fetchContentResponse struct {
	Content     string `json:"content"`
	ReadingTime string `json:"reading_time"`
}

// apiErrorResponse is this route's error shape.
//
// `error_message`, not the API's `errorMessage`: this is the web UI's script, and
// it reads `data.error_message`. The two surfaces spell it differently and each
// reads only its own.
type apiErrorResponse struct {
	ErrorMessage string `json:"error_message"`
}

// entryDownloadHandler re-scrapes an entry's article and saves it.
//
// Upstream's contract, and the reason it SAVES rather than just returning: the
// reader asked for the full text of a truncated article, and fetching it again on
// every visit would re-request the page for no benefit.
func (s *Server) entryDownloadHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.failJSON(e, http.StatusForbidden, "invalid CSRF token")
	}

	entry, err := s.store.EntryByID(user.ID, pathValue(e, "entryID"))
	if err != nil || entry == nil {
		return s.failJSON(e, http.StatusNotFound, "This entry does not exist.")
	}

	feed, feedErr := s.store.FeedByID(user.ID, entry.FeedID)
	if feedErr != nil || feed == nil {
		return s.failJSON(e, http.StatusNotFound, "This entry has no feed.")
	}

	// The same builder, and the same SSRF policy, as a refresh: this fetch is on a
	// URL the FEED supplied, so it gets the feed's identity rather than the
	// instance's.
	content, scrapeErr := handler.FetchContent(
		s.opts.HandlerOptions,
		handler.IdentityFromFeed(feed),
		entry.URL,
		feed.ScraperRules,
	)
	if scrapeErr != nil {
		return s.failJSON(e, http.StatusBadGateway, "Unable to fetch the original content: "+scrapeErr.Error())
	}

	entry.Content = content
	entry.ReadingTime = readingtime.EstimateReadingTime(content, user.DefaultReadingSpeed, user.CJKReadingSpeed)

	if saveErr := s.store.UpdateEntryContent(entry); saveErr != nil {
		return s.failJSON(e, http.StatusInternalServerError, "Unable to save the content.")
	}

	s.writeJSON(e, http.StatusOK, fetchContentResponse{
		Content:     content,
		ReadingTime: formatReadingTime(entry.ReadingTime),
	})
	return nil
}

// enclosureProgressionHandler saves a podcast's playback position.
func (s *Server) enclosureProgressionHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}
	if !s.checkFormCSRF(e) {
		return s.failJSON(e, http.StatusForbidden, "invalid CSRF token")
	}

	entry, position, found := s.entryForEnclosure(e, user.ID)
	if !found || position >= len(entry.Enclosures) {
		return s.failJSON(e, http.StatusNotFound, "This enclosure does not exist.")
	}

	var body struct {
		Progression int64 `json:"progression"`
	}
	if err := json.NewDecoder(e.Request.Body).Decode(&body); err != nil {
		return s.failJSON(e, http.StatusBadRequest, "invalid request body")
	}

	entry.Enclosures[position].MediaProgression = body.Progression
	if err := s.store.UpdateEntryContent(entry); err != nil {
		return s.failJSON(e, http.StatusInternalServerError, "Unable to save the position.")
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// entryForEnclosure splits `<entryID>-<index>` and loads the entry.
//
// The split is on the LAST dash because a PocketBase record id has no dashes,
// which keeps the left part unambiguous.
func (s *Server) entryForEnclosure(e *core.RequestEvent, userID string) (*model.Entry, int, bool) {
	raw := pathValue(e, "entryID")

	index := strings.LastIndex(raw, "-")
	if index <= 0 || index == len(raw)-1 {
		return nil, 0, false
	}

	position, err := strconv.Atoi(raw[index+1:])
	if err != nil || position < 0 {
		return nil, 0, false
	}

	entry, entryErr := s.store.EntryByID(userID, raw[:index])
	if entryErr != nil || entry == nil {
		return nil, 0, false
	}
	return entry, position, true
}

// writeJSON writes a JSON body.
func (*Server) writeJSON(e *core.RequestEvent, status int, payload any) {
	e.Response.Header().Set("Content-Type", "application/json; charset=utf-8")
	e.Response.WriteHeader(status)
	_ = json.NewEncoder(e.Response).Encode(payload)
}

// writeJSONError writes this route family's error envelope.
func (s *Server) writeJSONError(e *core.RequestEvent, status int, message string) {
	s.writeJSON(e, status, apiErrorResponse{ErrorMessage: message})
}

// formatReadingTime renders a reading time the way the page shows it.
//
// The script puts this string straight into the reading-time element, so it has
// to be the finished sentence rather than a number.
func formatReadingTime(minutes int) string {
	if minutes <= 0 {
		return ""
	}
	if minutes == 1 {
		return "1 min read"
	}
	return strconv.Itoa(minutes) + " min read"
}

// failJSON writes the JSON error and returns nil.
//
// A handler uses it as `return s.failJSON(...)` because the error IS the
// response: there is nothing left to report upward, and returning it as well
// would make the framework answer a second time.
func (s *Server) failJSON(e *core.RequestEvent, status int, message string) error {
	s.writeJSONError(e, status, message)
	return nil
}
