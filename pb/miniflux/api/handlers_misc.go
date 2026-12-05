package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// Version, integrations, discovery, enclosures and content scraping.

// versionResponse is upstream's `GET /v1/version` body.
type versionResponse struct {
	Version string `json:"version"`
}

// versionHandler serves `GET /v1/version`.
//
// It is PUBLIC: a client probes it before it has credentials, to find out whether
// the URL it was given is a Miniflux instance at all. Requiring auth here would
// make that probe answer 401, which is indistinguishable from a wrong password.
func (s *Server) versionHandler(e *core.RequestEvent) error {
	s.writeJSON(e, http.StatusOK, versionResponse{Version: s.opts.Version})
	return nil
}

// integrationsStatusResponse is `GET /v1/integrations/status`.
//
// Upstream reports which third-party integrations the instance enabled, so its
// client can hide the buttons that use them. This port has none of them, so every
// flag is false — which is the truth, and is what makes a client hide a button
// rather than offer one whose endpoint does not exist.
type integrationsStatusResponse struct {
	HasIntegrations   bool `json:"has_integrations"`
	PinboardEnabled   bool `json:"pinboard_enabled"`
	InstapaperEnabled bool `json:"instapaper_enabled"`
	BetasEnabled      bool `json:"betas_enabled"`
}

// integrationsStatusHandler serves `GET /v1/integrations/status`.
func (s *Server) integrationsStatusHandler(e *core.RequestEvent) error {
	if _, ok := s.requireCaller(e); !ok {
		return nil
	}
	s.writeJSON(e, http.StatusOK, integrationsStatusResponse{})
	return nil
}

// discoverHandler serves `POST /v1/discover`.
//
// It turns the URL a reader pasted into the subscriptions it names. A nil
// discovery service is a 503 rather than an empty list: an empty list reads as
// "that site has no feed", which is a different and wrong statement.
func (s *Server) discoverHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	if s.opts.Discovery == nil {
		return s.apiError(e, http.StatusServiceUnavailable, "subscription discovery is not available")
	}

	var body struct {
		URL string `json:"url"`
	}
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	target := strings.TrimSpace(body.URL)
	if target == "" {
		return s.apiError(e, http.StatusBadRequest, "URL is required")
	}

	found, err := s.opts.Discovery.Discover(c.userID(), target)
	if err != nil {
		return s.apiError(e, http.StatusBadRequest, err.Error())
	}

	s.writeJSON(e, http.StatusOK, found)
	return nil
}

// splitEnclosureID splits `<entryID>-<index>` into its parts.
//
// The id is synthesised — an enclosure is a JSON array element, so it has no row
// id of its own — and the SPLIT IS ON THE LAST DASH: a PocketBase record id has
// no dashes, so the left part is unambiguous even if a future id format gained
// one.
func splitEnclosureID(raw string) (string, int, bool) {
	index := strings.LastIndex(raw, "-")
	if index <= 0 || index == len(raw)-1 {
		return "", 0, false
	}

	position, err := strconv.Atoi(raw[index+1:])
	if err != nil || position < 0 {
		return "", 0, false
	}
	return raw[:index], position, true
}

// enclosureHandler serves `GET /v1/enclosures/{enclosureID}`.
func (s *Server) enclosureHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entry, position, found := s.entryForEnclosure(e, c.userID())
	if !found || position >= len(entry.Enclosures) {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	s.writeJSON(e, http.StatusOK, entry.Enclosures[position])
	return nil
}

// updateEnclosureHandler serves `PUT /v1/enclosures/{enclosureID}`.
//
// It saves a reader's playback position for a podcast enclosure, which is why the
// only field it accepts is the progression: the URL and the type belong to the
// feed, and a client that could rewrite them could point an enclosure at
// anything.
func (s *Server) updateEnclosureHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entry, position, found := s.entryForEnclosure(e, c.userID())
	if !found || position >= len(entry.Enclosures) {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	var body struct {
		MediaProgression int64 `json:"media_progression"`
	}
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	entry.Enclosures[position].MediaProgression = body.MediaProgression
	if err := s.store.UpdateEntryTitleAndContent(entry); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// entryForEnclosure resolves an enclosure id to its entry and its position.
func (s *Server) entryForEnclosure(e *core.RequestEvent, userID string) (*model.Entry, int, bool) {
	entryID, position, ok := splitEnclosureID(pathParam(e, "enclosureID"))
	if !ok {
		return nil, 0, false
	}

	entry, err := s.store.EntryByID(userID, entryID)
	if err != nil || entry == nil {
		return nil, 0, false
	}
	return entry, position, true
}

// fetchContentHandler serves `GET /v1/entries/{entryID}/fetch-content`.
//
// It re-scrapes the article and returns what it found WITHOUT saving it, which is
// upstream's contract: the client shows the reader the full text of a truncated
// entry and only saves it if they ask.
func (s *Server) fetchContentHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	entry, err := s.store.EntryByID(c.userID(), pathParam(e, "entryID"))
	if err != nil || entry == nil {
		s.writeEntryLookupError(e, err)
		return nil
	}

	if s.opts.ContentFetcher == nil {
		return s.apiError(e, http.StatusServiceUnavailable, "content scraping is not available")
	}

	content, err := s.opts.ContentFetcher.FetchContent(entry)
	if err != nil {
		return s.apiError(e, http.StatusInternalServerError, err.Error())
	}

	s.writeJSON(e, http.StatusOK, map[string]string{"content": content})
	return nil
}

// ContentFetcher re-scrapes an entry's article.
type ContentFetcher interface {
	// FetchContent returns the full text of an entry's URL.
	FetchContent(entry *model.Entry) (string, error)
}
