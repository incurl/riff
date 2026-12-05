package api

import (
	"bytes"
	"net/http"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/opml"
)

// The OPML endpoints: `GET /v1/export` and `POST /v1/import`.
//
// The parsing, the outline handling and the Miniflux-extension attributes are the
// ported `reader/opml` package. This file is the HTTP surface and the adapter
// that lets that package see the store — the same split the UI's import/export
// pages have, because a client exporting over the API and a reader clicking
// "Export" must get the same document.

// opmlStore adapts the API's Store to the OPML importer's contract.
//
// The importer declares its own narrow interface and wants a plain `bool` from
// `FeedURLExists`; this is where the two meet. It is a second adapter rather than
// a shared one because the UI's is bound to the UI's Store, and the two packages
// must not depend on each other to share a six-line type.

type opmlStore struct {
	store Store
}

func (a opmlStore) Feeds(userID string) (model.Feeds, error) { return a.store.Feeds(userID) }

func (a opmlStore) FeedURLExists(userID, feedURL string) bool {
	exists, _ := a.store.FeedURLExists(userID, feedURL)
	return exists
}

func (a opmlStore) CreateFeed(feed *model.Feed) error { return a.store.CreateFeed(feed) }

func (a opmlStore) FirstCategory(userID string) (*model.Category, error) {
	return a.store.FirstCategory(userID)
}

func (a opmlStore) CategoryByTitle(userID, title string) (*model.Category, error) {
	return a.store.CategoryByTitle(userID, title)
}

func (a opmlStore) CreateCategory(category *model.Category) error {
	return a.store.CreateCategory(category)
}

// exportHandler serves `GET /v1/export`.
//
// The body is an OPML document, not JSON — upstream answers the same way, and a
// client writes it straight to disk.
func (s *Server) exportHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	document, err := opml.NewHandler(opmlStore{store: s.store}).Export(c.userID())
	if err != nil {
		s.writeStoreError(e, err)
		return nil
	}

	e.Response.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	e.Response.Header().Set("Content-Disposition", `attachment; filename="subscriptions.opml"`)
	_, writeErr := e.Response.Write([]byte(document))
	return writeErr
}

// importHandler serves `POST /v1/import`.
//
// The body is the OPML document itself (upstream reads the raw request body, not
// a multipart part), so a client can `curl --data-binary @file.opml`.
func (s *Server) importHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	body := new(bytes.Buffer)
	if _, err := body.ReadFrom(http.MaxBytesReader(nil, e.Request.Body, maxOPMLBytes)); err != nil {
		return s.apiError(e, http.StatusBadRequest, "the OPML file could not be read")
	}

	result, err := opml.NewHandler(opmlStore{store: s.store}).Import(c.userID(), bytes.NewReader(body.Bytes()))
	if err != nil {
		s.writeError(e, http.StatusBadRequest, err.Error())
		return nil
	}

	// Upstream answers with the importer's report, which is what a client prints
	// to tell the reader how many subscriptions it took.
	s.writeJSON(e, http.StatusOK, result)
	return nil
}

// maxOPMLBytes bounds an OPML upload.
//
// 4 MiB is far more than a subscription list needs: the format is one
// `<outline>` per feed, so even a 10,000-feed export is well under a megabyte.
const maxOPMLBytes = 4 << 20
