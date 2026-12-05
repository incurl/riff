package api

import (
	"net/http"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/miniflux/model"
)

// The account endpoints.
//
// Upstream owns its `users` table; this port owns none of it. A Miniflux user IS
// a PocketBase `users` record, so every endpoint here reads or writes that
// collection — which is what makes one password, one profile and one avatar
// serve the SPA, the wiki and the forum as well as this reader.

// usersResponse is upstream's listing envelope.
type usersResponse struct {
	Total int           `json:"total"`
	Users []*model.User `json:"users"`
}

// userRequest is the create/update body.
//
// `is_admin` is accepted for wire compatibility but does NOT grant PocketBase's
// superuser flag: a superuser is a different collection here, and letting an API
// call mint one would be a privilege escalation through a header.
type userRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	IsAdmin  bool   `json:"is_admin"`
	Theme    string `json:"theme"`
	Language string `json:"language"`
	Timezone string `json:"timezone"`
	Email    string `json:"email"`
}

// currentUserHandler serves `GET /v1/me`.
//
// It is the first call every Miniflux client makes, and it is also how a client
// discovers whether the credentials it was given work at all.
func (s *Server) currentUserHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	s.writeJSON(e, http.StatusOK, c.User)
	return nil
}

// listUsersHandler serves `GET /v1/users`.
func (s *Server) listUsersHandler(e *core.RequestEvent) error {
	if _, ok := s.requireAdmin(e); !ok {
		return nil
	}

	records, err := s.app.FindAllRecords("users")
	if err != nil {
		return s.storeError(e, err)
	}

	users := make([]*model.User, 0, len(records))
	for _, record := range records {
		users = append(users, s.userFor(record))
	}

	s.writeJSON(e, http.StatusOK, usersResponse{Total: len(users), Users: users})
	return nil
}

// getUserHandler serves `GET /v1/users/{identifier}`.
//
// The segment is an ID OR a username, which is upstream's `dispatchUserLookup`:
// its clients look a user up by name and its own UI links by id.
func (s *Server) getUserHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	identifier := pathParam(e, "identifier")

	record, err := s.app.FindRecordById("users", identifier)
	if err != nil {
		record, err = s.app.FindFirstRecordByData("users", "username", identifier)
		if err != nil {
			return s.apiError(e, http.StatusNotFound, "resource not found")
		}
	}

	// A reader may read themselves; anybody else needs to administer the
	// instance. Upstream's `UserIsAdmin()` gate, expressed on this port's flag.
	if record.Id != c.userID() && !c.isAdmin() {
		return s.apiError(e, http.StatusForbidden, "access forbidden")
	}

	s.writeJSON(e, http.StatusOK, s.userFor(record))
	return nil
}

// createUserHandler serves `POST /v1/users`.
func (s *Server) createUserHandler(e *core.RequestEvent) error {
	if _, ok := s.requireAdmin(e); !ok {
		return nil
	}

	var body userRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	username := strings.TrimSpace(body.Username)
	if username == "" {
		return s.apiError(e, http.StatusBadRequest, "username is required")
	}
	if body.Password == "" {
		return s.apiError(e, http.StatusBadRequest, "password is required")
	}

	collection, err := s.app.FindCollectionByNameOrId("users")
	if err != nil {
		return s.storeError(e, err)
	}

	record := core.NewRecord(collection)
	record.Set("username", username)
	record.SetPassword(body.Password)

	// An email is required by the collection and a Miniflux client has no
	// concept of one, so a derived address is used rather than refusing the
	// create. The address is on the instance domain, which makes it obviously
	// generated, and the reader can change it in the SPA afterwards.
	email := strings.TrimSpace(body.Email)
	if email == "" {
		email = username + "@miniflux.local"
	}
	record.Set("email", email)

	if err := s.app.Save(record); err != nil {
		return s.apiError(e, http.StatusBadRequest, err.Error())
	}

	// The preferences row is written eagerly so the values the create asked for
	// are the ones the reader gets. A missing row is tolerated everywhere, so a
	// failure here is logged rather than turned into a failed create.
	preferences := &model.User{
		ID:             record.Id,
		Theme:          body.Theme,
		Language:       body.Language,
		Timezone:       body.Timezone,
		EntriesPerPage: 100,
	}
	if err := s.store.CreateUserPreferences(preferences); err != nil {
		s.writeErrorLog("could not create the preferences row of a new account", "user", record.Id)
	}

	s.writeJSON(e, http.StatusCreated, s.userFor(record))
	return nil
}

// updateUserHandler serves `PUT /v1/users/{userID}`.
func (s *Server) updateUserHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	userID := pathParam(e, "userID")
	if userID != c.userID() && !c.isAdmin() {
		return s.apiError(e, http.StatusForbidden, "access forbidden")
	}

	record, err := s.app.FindRecordById("users", userID)
	if err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	var body userRequest
	if err := decodeBody(e, &body); err != nil {
		return s.apiError(e, http.StatusBadRequest, "invalid request body")
	}

	// A blank field means "leave it". Clearing a password by omission would
	// lock a reader out of their own account.
	if body.Username != "" {
		record.Set("username", body.Username)
	}
	if body.Email != "" {
		record.Set("email", body.Email)
	}
	if body.Password != "" {
		record.SetPassword(body.Password)
	}

	if err := s.app.Save(record); err != nil {
		return s.apiError(e, http.StatusBadRequest, err.Error())
	}

	preferences := s.userFor(record)
	if body.Theme != "" {
		preferences.Theme = body.Theme
	}
	if body.Language != "" {
		preferences.Language = body.Language
	}
	if body.Timezone != "" {
		preferences.Timezone = body.Timezone
	}
	if err := s.store.UpdateUserPreferences(preferences); err != nil {
		return s.storeError(e, err)
	}

	s.writeJSON(e, http.StatusOK, s.userFor(record))
	return nil
}

// removeUserHandler serves `DELETE /v1/users/{userID}`.
func (s *Server) removeUserHandler(e *core.RequestEvent) error {
	c, ok := s.requireAdmin(e)
	if !ok {
		return nil
	}

	userID := pathParam(e, "userID")
	if userID == c.userID() {
		// Deleting yourself is a lockout, and the admin UI is the place to do it
		// deliberately rather than by a stray API call.
		return s.apiError(e, http.StatusBadRequest, "you cannot remove your own account")
	}

	record, err := s.app.FindRecordById("users", userID)
	if err != nil {
		return s.apiError(e, http.StatusNotFound, "resource not found")
	}

	if err := s.app.Delete(record); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}

// markUserAsReadHandler serves `PUT /v1/users/{userID}/mark-all-as-read`.
func (s *Server) markUserAsReadHandler(e *core.RequestEvent) error {
	c, ok := s.requireCaller(e)
	if !ok {
		return nil
	}

	userID := pathParam(e, "userID")
	if userID != c.userID() && !c.isAdmin() {
		return s.apiError(e, http.StatusForbidden, "access forbidden")
	}

	if err := s.store.MarkAllAsRead(userID); err != nil {
		return s.storeError(e, err)
	}

	e.Response.WriteHeader(http.StatusNoContent)
	return nil
}
