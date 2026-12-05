package ui

import (
	"bytes"
	"net/http"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/opml"
)

// The OPML tool (requirement 10).
//
// A reader moving from another feed reader arrives with an OPML file, and a
// reader leaving this one expects to take their subscriptions with them. Both
// halves are here: `GET /flux/export` writes the file, and the import page reads
// one.
//
// The parsing, the outline handling and the Miniflux-extension attributes are the
// ported `reader/opml` package — this file is the HTTP surface and the adapter
// that lets that package see the store.

// opmlStore adapts the UI's Store to the OPML importer's contract.
//
// It exists because the importer declares its OWN narrow interface (it must not
// import the UI's, which is larger): the two are the same store seen through two
// purpose-shaped windows, and this is where they meet.
type opmlStore struct {
	store Store
}

// Feeds returns a reader's feeds with their categories resolved.
func (a opmlStore) Feeds(userID string) (model.Feeds, error) { return a.store.Feeds(userID) }

// FeedURLExists reports whether the reader already subscribes to this URL.
func (a opmlStore) FeedURLExists(userID, feedURL string) bool {
	return a.store.FeedURLExists(userID, feedURL)
}

// CreateFeed inserts an imported feed.
func (a opmlStore) CreateFeed(feed *model.Feed) error { return a.store.CreateFeed(feed) }

// FirstCategory returns a reader's first category.
func (a opmlStore) FirstCategory(userID string) (*model.Category, error) {
	return a.store.FirstCategory(userID)
}

// CategoryByTitle returns a reader's category by title.
func (a opmlStore) CategoryByTitle(userID, title string) (*model.Category, error) {
	return a.store.CategoryByTitle(userID, title)
}

// CreateCategory inserts a category an import needed.
func (a opmlStore) CreateCategory(category *model.Category) error {
	return a.store.CreateCategory(category)
}

// opmlExportHandler writes the reader's subscriptions as an OPML document.
//
// The response is an ATTACHMENT, not a page: the browser must offer to save the
// file rather than render it, and the filename names the instance so a reader with
// several instances can tell two exports apart.
func (s *Server) opmlExportHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	exporter := opml.NewHandler(opmlStore{store: s.store})
	document, err := exporter.Export(user.ID)
	if err != nil {
		return e.InternalServerError(err.Error(), nil)
	}

	e.Response.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
	e.Response.Header().Set("Content-Disposition", `attachment; filename="subscriptions.opml"`)
	_, err = e.Response.Write([]byte(document))
	return err
}

// opmlImportPageHandler renders the import page.
func (s *Server) opmlImportPageHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	view := s.newView(e, user)
	view.Set("menu", "import")
	view.Set("countUnread", countUnread(s, user.ID))

	return view.render("import")
}

// opmlUploadHandler imports an uploaded OPML document.
//
// The upload is bounded before it is read: an OPML file is a list of URLs, so a
// legitimate one is kilobytes, and the ceiling is what stops a 100 MB upload from
// being buffered in memory on a 256 MB machine (`internal/guard` bounds the body
// globally, this is the local, tighter bound).
func (s *Server) opmlUploadHandler(e *core.RequestEvent) error {
	user, ok := s.requireUser(e)
	if !ok {
		return nil
	}

	if err := e.Request.ParseMultipartForm(maxOPMLBytes); err != nil {
		return e.BadRequestError("invalid upload", nil)
	}

	file, _, err := e.Request.FormFile("opml_file")
	if err != nil {
		return e.BadRequestError("no OPML file was uploaded", nil)
	}
	defer file.Close()

	body := new(bytes.Buffer)
	if _, err := body.ReadFrom(http.MaxBytesReader(nil, file, maxOPMLBytes)); err != nil {
		return e.BadRequestError("the OPML file could not be read", nil)
	}

	importer := opml.NewHandler(opmlStore{store: s.store})
	result, err := importer.Import(user.ID, bytes.NewReader(body.Bytes()))
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}

	view := s.newView(e, user)
	view.Set("menu", "import")
	view.Set("countUnread", countUnread(s, user.ID))
	view.Set("importResult", result)

	return view.render("import")
}

// maxOPMLBytes bounds an OPML upload.
//
// 4 MiB is far more than a subscription list needs: the format is one `<outline>`
// per feed, so even a 10,000-feed export is well under a megabyte.
const maxOPMLBytes = 4 << 20
