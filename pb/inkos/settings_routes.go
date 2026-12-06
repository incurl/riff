package inkos

import (
	"net/http"

	pkgerrors "github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// The validation refusals, named so a test can assert the reason and an operator
// can be told which field is wrong.
var (
	errProviderName         = pkgerrors.New("inkos: every provider needs a name")
	errProviderBaseURL      = pkgerrors.New("inkos: every provider needs a base URL")
	errProviderDuplicate    = pkgerrors.New("inkos: two providers share a name")
	errStageProvider        = pkgerrors.New("inkos: every stage needs a provider")
	errStageProviderUnknown = pkgerrors.New("inkos: a stage names a provider that is not configured")
	errStageModel           = pkgerrors.New("inkos: every stage needs a model")
)

// requireAdministrator refuses anybody who is not a PocketBase superuser.
//
// `e.Auth` is NIL for an anonymous caller — dereferencing it panics, and
// PocketBase's recovery turns that into a 500 rather than the 403 the gate means.
// The nil check IS the gate, not a formality.
//
// 403 rather than 404: the endpoint's existence is not the secret, the
// configuration is. Hiding it would only make an operator think it was not
// mounted.
func requireAdministrator(e *core.RequestEvent) error {
	if e.Auth == nil || !e.Auth.IsSuperuser() {
		return e.ForbiddenError("administrator access is required", nil)
	}

	return nil
}

// getSettingsHandler returns the module's configuration.
//
// The API keys are REMOVED and `api_key_set` is filled in beside each provider, so
// a client can tell "no key" from "a key is stored" without ever receiving one.
// A form that cannot make that distinction clears the credential on its next save.
func (m *Module) getSettingsHandler(e *core.RequestEvent) error {
	if err := requireAdministrator(e); err != nil {
		return err
	}

	return e.JSON(http.StatusOK, PublicSettings(LoadSettings(m.app)))
}

// updateSettingsHandler stores the module's configuration.
//
// # THE STORED KEY IS PRESERVED WHEN THE BODY OMITS IT
//
// The key is write-only, so a form that read the settings and saved them back
// sends an EMPTY key. Writing that verbatim would clear the credential, and the
// next chapter would fail with an auth error the author never sees. SaveSettings
// puts the stored key back; this handler is where the request becomes that call.
func (m *Module) updateSettingsHandler(e *core.RequestEvent) error {
	if err := requireAdministrator(e); err != nil {
		return err
	}

	var request Settings
	if err := decodeBody(e.Request, &request); err != nil {
		return e.BadRequestError("the settings body is not valid JSON", err)
	}

	if err := validateSettings(request); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}

	if err := SaveSettings(m.app, request); err != nil {
		return e.InternalServerError("could not save the settings", err)
	}

	return e.JSON(http.StatusOK, PublicSettings(LoadSettings(m.app)))
}

// validateSettings refuses a configuration that would fail at run time.
//
// The router already refuses a provider with no name or no base URL, and a stage
// with no model would surface minutes into a chapter — as a job failure the author
// reads long after the cause. Refusing it at the save is the difference between a
// form error and a wasted run.
func validateSettings(settings Settings) error {
	names := make(map[string]bool, len(settings.Providers))
	for _, provider := range settings.Providers {
		if provider.Name == "" {
			return errProviderName
		}
		if provider.BaseURL == "" {
			return errProviderBaseURL
		}
		if names[provider.Name] {
			return errProviderDuplicate
		}

		names[provider.Name] = true
	}

	for _, config := range settings.Stages {
		if config.Provider == "" {
			return errStageProvider
		}
		if !names[config.Provider] {
			return errStageProviderUnknown
		}
		if config.Model == "" {
			return errStageModel
		}
	}

	return nil
}
