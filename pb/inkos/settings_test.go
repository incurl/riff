package inkos

import (
	"net/http"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestAdmin creates a PocketBase SUPERUSER and returns its token.
//
// The settings surface is administrator-only, and a superuser is not a `users`
// record — which is exactly why this helper is separate from newTestUser.
func newTestAdmin(t *testing.T, app core.App, email string) (*core.Record, string) {
	t.Helper()

	collection, err := app.FindCachedCollectionByNameOrId(core.CollectionNameSuperusers)
	require.NoError(t, err)

	record := core.NewRecord(collection)
	record.Set("email", email)
	record.Set("password", "a-very-long-password-1")
	require.NoError(t, app.Save(record))

	token, err := record.NewAuthToken()
	require.NoError(t, err)

	return record, token
}

// aValidSettingsBody is a configuration the validator accepts.
const aValidSettingsBody = `{"providers":[{"name":"openai","base_url":"https://api.openai.com/v1","api_key":"sk-SECRET-KEY"}],` +
	`"stages":{"default":{"provider":"openai","model":"gpt-4o"}}}`

// TestSettings_AnAdministratorCanConfigureAModel pins the write path, and that the
// module becomes able to write a chapter afterwards.
//
// Before this, `main.go` passed no providers, so `HasModel()` was false and EVERY
// chapter write answered 503: the module shipped unable to do the one thing it is
// for.
func TestSettings_AnAdministratorCanConfigureAModel(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestAdmin(t, app, "admin@example.com")

	// Before: no model.
	require.False(t, NewModule(app, Options{}).HasModel(), "a fresh instance has no model")

	saved := call(t, mux, http.MethodPut, "/ink/api/settings", token, aValidSettingsBody)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())

	// After: a model is configured.
	assert.True(t, NewModule(app, Options{}).HasModel(),
		"the module must be able to write a chapter once a provider is stored")
}

// TestSettings_TheKeyIsNeverReturned pins the read-side masking.
//
// The provider key is a bearer credential for a model endpoint. A read that
// returned it would hand it to anything that can reach the settings route, and a
// form that cannot distinguish "no key" from "a key is stored" clears the
// credential on its next save.
func TestSettings_TheKeyIsNeverReturned(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestAdmin(t, app, "admin@example.com")

	require.Equal(t, http.StatusOK, call(t, mux, http.MethodPut, "/ink/api/settings", token, aValidSettingsBody).Code)

	read := call(t, mux, http.MethodGet, "/ink/api/settings", token, "")
	require.Equal(t, http.StatusOK, read.Code, read.Body.String())

	assert.NotContains(t, read.Body.String(), "sk-SECRET-KEY", "the key must never be returned")
	assert.Contains(t, read.Body.String(), `"api_key_set":true`,
		"the client must be told a key IS stored")
}

// TestSettings_ASaveWithoutTheKeyKeepsTheStoredOne pins the trap the masking
// creates.
//
// A form that read the settings and saves them back sends an EMPTY key — because
// that is what it was given. Writing that verbatim would CLEAR the credential, and
// the next chapter would fail with an auth error the author never sees.
func TestSettings_ASaveWithoutTheKeyKeepsTheStoredOne(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestAdmin(t, app, "admin@example.com")

	require.Equal(t, http.StatusOK, call(t, mux, http.MethodPut, "/ink/api/settings", token, aValidSettingsBody).Code)

	// The form saves back what it read: the same provider, with NO key.
	withoutKey := `{"providers":[{"name":"openai","base_url":"https://api.openai.com/v1"}],` +
		`"stages":{"default":{"provider":"openai","model":"gpt-4o"}}}`
	require.Equal(t, http.StatusOK, call(t, mux, http.MethodPut, "/ink/api/settings", token, withoutKey).Code)

	// The STORED row must still hold the key, or the next boot cannot call the model.
	stored := readSettingsRow(app)
	require.Len(t, stored.Providers, 1)
	assert.Equal(t, "sk-SECRET-KEY", stored.Providers[0].APIKey,
		"an omitted key must keep the stored one")
}

// TestSettings_AnOrdinaryAccountIsRefused pins the gate.
//
// The payload holds credentials, so an author must not reach it — and must not be
// able to learn whether a key is configured either.
func TestSettings_AnOrdinaryAccountIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	read := call(t, mux, http.MethodGet, "/ink/api/settings", token, "")
	assert.Equal(t, http.StatusForbidden, read.Code, read.Body.String())

	write := call(t, mux, http.MethodPut, "/ink/api/settings", token, aValidSettingsBody)
	assert.Equal(t, http.StatusForbidden, write.Code, write.Body.String())
}

// TestSettings_AnAnonymousCallerIsRefused pins the other half of the gate.
//
// `e.Auth` is nil for an anonymous caller — dereferencing it panics, and
// PocketBase's recovery turns that into a 500 rather than the 403 the gate means.
func TestSettings_AnAnonymousCallerIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	read := call(t, mux, http.MethodGet, "/ink/api/settings", "", "")
	assert.Equal(t, http.StatusForbidden, read.Code, read.Body.String())
}

// TestSettings_AConfigurationThatWouldFailAtRunTimeIsRefused pins the validation.
//
// A stage naming a provider that does not exist would surface MINUTES into a
// chapter, as a job failure the author reads long after the cause. Refusing it at
// the save is the difference between a form error and a wasted run.
func TestSettings_AConfigurationThatWouldFailAtRunTimeIsRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestAdmin(t, app, "admin@example.com")

	cases := map[string]string{
		"a provider with no name":            `{"providers":[{"base_url":"https://x"}],"stages":{}}`,
		"a provider with no base URL":        `{"providers":[{"name":"p"}],"stages":{}}`,
		"two providers with one name":        `{"providers":[{"name":"p","base_url":"https://x"},{"name":"p","base_url":"https://y"}],"stages":{}}`,
		"a stage with no provider":           `{"providers":[{"name":"p","base_url":"https://x"}],"stages":{"default":{"model":"m"}}}`,
		"a stage naming an unknown provider": `{"providers":[{"name":"p","base_url":"https://x"}],"stages":{"default":{"provider":"other","model":"m"}}}`,
		"a stage with no model":              `{"providers":[{"name":"p","base_url":"https://x"}],"stages":{"default":{"provider":"p"}}}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			response := call(t, mux, http.MethodPut, "/ink/api/settings", token, body)
			assert.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		})
	}
}

// TestSettings_AStoredChangeTakesEffectWithoutARestart pins the reason the router
// is read per run rather than built at construction.
//
// A chapter is minutes of model calls, so one row read per run is nothing next to
// the work it gates — and it is what makes an operator's save apply to the next
// chapter rather than the next deploy.
func TestSettings_AStoredChangeTakesEffectWithoutARestart(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestAdmin(t, app, "admin@example.com")

	module := NewModule(app, Options{})

	require.Equal(t, http.StatusOK, call(t, mux, http.MethodPut, "/ink/api/settings", token, aValidSettingsBody).Code)
	assert.True(t, module.HasModel(), "the same module instance must see the change")

	// And the router reflects it, without the module being rebuilt.
	router := module.currentRouter()
	require.NotNil(t, router)

	client, err := router.Client("default")
	require.NoError(t, err)
	assert.NotNil(t, client)
}

// TestSettings_TheSettingsCollectionIsServerOnly pins the collection rules.
//
// The payload holds credentials, so the generic collection REST API must refuse
// everybody but a superuser.
func TestSettings_TheSettingsCollectionIsServerOnly(t *testing.T) {
	app := newTestApp(t)

	collection, err := app.FindCollectionByNameOrId("inkos_settings")
	require.NoError(t, err)

	assert.Nil(t, collection.ListRule, "the list rule must not be public")
	assert.Nil(t, collection.ViewRule, "the view rule must not be public")
	assert.Nil(t, collection.CreateRule, "the create rule must be server-only")
	assert.Nil(t, collection.UpdateRule, "the update rule must be server-only")
	assert.Nil(t, collection.DeleteRule, "the delete rule must be server-only")
}

// TestSettings_TheCollectionIsNotInstanceSettings pins the storage decision.
//
// `instance_settings` is the instance's SHARED settings table, read by the umbrella
// title, the mailer, the reader and the download signer. A credential belonging to
// one module does not belong there.
func TestSettings_TheCollectionIsNotInstanceSettings(t *testing.T) {
	app := newTestApp(t)

	_, err := app.FindCollectionByNameOrId("inkos_settings")
	require.NoError(t, err)

	// The module never writes its credential into the shared table.
	assert.NotEqual(t, settingsCollection, "instance_settings")
	assert.True(t, strings.HasPrefix(settingsCollection, "inkos_"),
		"the settings live in the module's own collection")
}
