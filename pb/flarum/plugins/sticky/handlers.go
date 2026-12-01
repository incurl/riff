package sticky

import (
	"context"
	"net/http"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// stickyHandler serves POST /api/discussions/{id}/sticky.
func (p *Plugin) stickyHandler(e *core.RequestEvent) error {
	return p.setStickyHandler(e, true)
}

// unstickyHandler serves DELETE /api/discussions/{id}/sticky.
func (p *Plugin) unstickyHandler(e *core.RequestEvent) error {
	return p.setStickyHandler(e, false)
}

// setStickyHandler pins or unpins a discussion.
func (p *Plugin) setStickyHandler(e *core.RequestEvent, sticky bool) error {
	if _, err := api.RequireAuth(e); err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to do that.")
	}
	if err := api.VerifyCSRF(e); err != nil {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "The request could not be verified.")
	}

	discussionID := e.Request.PathValue("id")
	if discussionID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A discussion is required.")
	}

	allowed, err := api.Can(e, domain.PermissionStickyDiscussion, api.TypeDiscussion, discussionID)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The discussion could not be pinned.")
	}
	if !allowed {
		// Pinning is not an author power: upstream's policy has no
		// ownership rule for it.
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "You are not allowed to pin that discussion.")
	}

	if err := setSticky(e.App, p.physical, discussionID, sticky); err != nil {
		return api.WriteError(e, http.StatusNotFound, api.CodeNotFound, "That discussion does not exist.")
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{
		Data: map[string]any{
			"type": api.TypeDiscussion,
			"id":   discussionID,
			"attributes": map[string]any{
				"isSticky":  sticky,
				"canSticky": true,
			},
		},
	})
}

// isSticky reports whether a discussion is pinned.
//
// The read is MEMOIZED in the request context, so a page of discussions
// reads the row once per discussion rather than once per ATTRIBUTE — the
// sticky plugin contributes two attributes to every discussion, and both
// asked the same question.
//
// The memoization key names the collection, because the physical name is
// per instance and a cache shared by two collections would serve one
// collection's answer for the other's.
func isSticky(ctx context.Context, app core.App, physical, discussionID string) (bool, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"sticky.isSticky:"+physical+":"+discussionID,
		func() (any, error) {
			return readSticky(app, physical, discussionID)
		},
	)
	if err != nil {
		return false, err
	}

	sticky, ok := value.(bool)
	if !ok {
		// A cache that held something else is a bug, not a flag to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return readSticky(app, physical, discussionID)
	}

	return sticky, nil
}

// readSticky reads the pinned flag off the discussion row.
func readSticky(app core.App, physical, discussionID string) (bool, error) {
	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return false, errors.Wrapf(err, "sticky: the %q collection is missing", physical)
	}

	record, err := app.FindRecordById(collection, discussionID)
	if err != nil {
		return false, nil //nolint:nilerr // a gone discussion is simply not pinned
	}

	return record.GetBool(stickyField), nil
}

// setSticky writes the flag. A repeat is a no-op.
func setSticky(app core.App, physical, discussionID string, sticky bool) error {
	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return errors.Wrapf(err, "sticky: the %q collection is missing", physical)
	}

	record, err := app.FindRecordById(collection, discussionID)
	if err != nil {
		return errors.Wrap(err, "sticky: the discussion does not exist")
	}

	if record.GetBool(stickyField) == sticky {
		return nil
	}

	record.Set(stickyField, sticky)

	if err := app.Save(record); err != nil {
		return errors.Wrap(err, "sticky: the discussion could not be saved")
	}

	return nil
}
