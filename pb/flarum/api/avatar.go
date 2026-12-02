package api

import (
	"mime/multipart"
	"net/http"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"

	"github.com/incurl/riff/pb/flarum/repository"
	"github.com/incurl/riff/pb/flarum/session"
)

// The account's avatar, written through the forum.
//
// **THE PICTURE IS THE SHARED `users.avatar` FILE**, not a forum store of its
// own: one avatar per account, the same one the Memos SPA, the admin UI and the
// wiki show (see `repository.SharedUsersCollection` and the wiki's
// `api_avatar.go`, which writes the same field). The reader
// (`pb/flarum/avatar.go`) streams the bytes at `{basePath}/avatars/{id}`; these
// handlers are the WRITE side, because the vendored `AvatarEditor` posts to
// `{apiUrl}/users/{id}/avatar` and the port had no such route — so the profile
// page's avatar editor was a control the forum could not honour.
//
// **POCKETBASE'S FILE FIELD IS THE VALIDATOR.** The collection defines the
// MIME allow-list and the size cap, and `Save` reports a violation as a
// validation error; a second copy of those rules here could drift from the one
// the admin UI and the Memos SPA enforce.
const (
	// avatarFieldName is PocketBase's built-in file field on the `users`
	// collection.
	avatarFieldName = "avatar"

	// avatarMaxUploadBytes is how much of the body is buffered before
	// PocketBase's own cap is applied. It is generous on purpose: the field's
	// limit is the rule, and this only stops an unbounded body being read.
	avatarMaxUploadBytes = 8 << 20

	// avatarMultipartOverheadBytes is the slack allowed on top of the file
	// size for the multipart envelope.
	avatarMultipartOverheadBytes = 64 << 10
)

// errNoAvatarUpload reports a multipart body with no file part.
var errNoAvatarUpload = errors.New("forum: no avatar file part")

// avatarHandler serves POST and DELETE {api}/users/{id}/avatar.
//
// One handler for both verbs, because the frontend rewrites a DELETE into a
// POST carrying `X-HTTP-Method-Override` (the core's `Application.request`),
// and PocketBase's router matches the real method before any handler runs — so
// a DELETE-only route is unreachable from the SPA.
func (s *Server) avatarHandler(e *core.RequestEvent) error {
	switch EffectiveMethod(e) {
	case http.MethodDelete:
		return s.deleteAvatarHandler(e)
	case http.MethodPost:
		return s.uploadAvatarHandler(e)
	default:
		return fail(e, errMethodNotAllowed())
	}
}

// uploadAvatarHandler stores a new avatar for an account.
//
// The body is `multipart/form-data` with the file under `avatar` (upstream's
// field name) or `file` (the wiki's).
func (s *Server) uploadAvatarHandler(e *core.RequestEvent) error {
	actor, record, ok := s.avatarTarget(e)
	if !ok {
		// The refusal has already been written: `fail` renders the document
		// and returns nil, so the caller cannot pass the error along.
		return nil
	}

	e.Request.Body = http.MaxBytesReader(e.Response, e.Request.Body, avatarMaxUploadBytes+avatarMultipartOverheadBytes)

	header, err := avatarUploadPart(e)
	if err != nil {
		return fail(e, errValidation("An avatar file is required."))
	}

	file, err := filesystem.NewFileFromMultipart(header)
	if err != nil {
		return fail(e, errValidation("The avatar could not be read."))
	}

	record.Set(avatarFieldName, file)
	if err := s.app.Save(record); err != nil {
		// The field's size and MIME rules report here, and they are the
		// caller's mistake rather than a server fault.
		return fail(e, errValidation(err.Error()))
	}

	return s.writeAvatarDocument(e, actor, record.Id)
}

// deleteAvatarHandler clears an account's avatar.
func (s *Server) deleteAvatarHandler(e *core.RequestEvent) error {
	actor, record, ok := s.avatarTarget(e)
	if !ok {
		return nil
	}

	record.Set(avatarFieldName, nil)
	if err := s.app.Save(record); err != nil {
		return fail(e, errInternal("The avatar could not be removed.", err))
	}

	return s.writeAvatarDocument(e, actor, record.Id)
}

// avatarTarget resolves the request's caller and the account it names, and
// refuses a caller who may not change that account's picture.
//
// The rule is the one the profile write takes (`updateUserHandler`): the
// account ITSELF, or an administrator. It is also what the resource's
// `canEditAvatar` flag answers, so the control and the endpoint agree.
//
// The refusals are 403 rather than 404 — the account is public, so there is no
// existence to hide.
//
// The third answer is "keep going", not an error: `fail` WRITES the document
// and returns nil, so a handler that passed its value along would carry on with
// a nil record.
func (s *Server) avatarTarget(e *core.RequestEvent) (session.Actor, *core.Record, bool) {
	actor, err := s.requireAuth(e)
	if err != nil {
		_ = fail(e, err)
		return session.Actor{}, nil, false
	}

	if err := sessionCSRF(e); err != nil {
		_ = fail(e, errForbidden("The request could not be verified."))
		return session.Actor{}, nil, false
	}

	id := e.Request.PathValue("id")
	if id == "" {
		_ = fail(e, errNotFound("That user does not exist."))
		return session.Actor{}, nil, false
	}

	if actor.ID() != id && !actor.IsAdmin() {
		_ = fail(e, errForbidden("You are not allowed to change that account's avatar."))
		return session.Actor{}, nil, false
	}

	record, err := s.app.FindRecordById(repository.SharedUsersCollection, id)
	if err != nil {
		_ = fail(e, errNotFound("That user does not exist."))
		return session.Actor{}, nil, false
	}

	// A PocketBase superuser lives in `_superusers`, which has no avatar
	// field; the caller has already resolved to a `users` row by now, so this
	// only guards a hand-built path.
	if record.Collection().Fields.GetByName(avatarFieldName) == nil {
		_ = fail(e, errValidation("This account has no avatar."))
		return session.Actor{}, nil, false
	}

	return actor, record, true
}

// writeAvatarDocument answers with the UPDATED ACCOUNT, which is what the
// frontend expects: `AvatarEditor.success` hands the body to
// `app.store.pushPayload`, so the response must be a JSON:API document whose
// `data` is the user resource.
func (s *Server) writeAvatarDocument(e *core.RequestEvent, actor session.Actor, id string) error {
	user, err := s.repo.UserByID(id)
	if err != nil {
		return fail(e, errInternal("The account could not be loaded.", err))
	}

	return s.writeDocument(e, Document{Data: s.userResourceAsCaller(e.Request.Context(), actor, user)})
}

// avatarUploadPart returns the uploaded file.
//
// The field name is the client's: upstream's `AvatarEditor` sends `avatar`,
// and the wiki's own surface (and a hand-written curl) may send `file`. Any
// single file part is accepted as a last resort, because the shape of the
// envelope is not what the contract fixes.
func avatarUploadPart(e *core.RequestEvent) (*multipart.FileHeader, error) {
	for _, name := range []string{avatarFieldName, "file"} {
		if _, header, err := e.Request.FormFile(name); err == nil {
			return header, nil
		}
	}

	if err := e.Request.ParseMultipartForm(avatarMaxUploadBytes + avatarMultipartOverheadBytes); err == nil {
		for _, headers := range e.Request.MultipartForm.File {
			if len(headers) > 0 {
				return headers[0], nil
			}
		}
	}

	return nil, errNoAvatarUpload
}
