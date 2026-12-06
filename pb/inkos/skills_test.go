package inkos

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSkills_TheBuiltinCatalogueLoads pins that the embedded documents are real: a
// skill that fails to parse is skipped at load, so an empty catalogue would look like
// "no skills" rather than "the file is broken".
func TestSkills_TheBuiltinCatalogueLoads(t *testing.T) {
	registry := loadBuiltinSkills()

	if len(registry.List()) == 0 {
		t.Fatal("the module ships a builtin skill; the catalogue must not be empty")
	}

	for _, item := range registry.List() {
		assert.NotEmpty(t, item.ID)
		assert.NotEmpty(t, item.Description)
		assert.NotEmpty(t, item.Body, "a skill with no method teaches nothing")
		assert.Equal(t, "builtin", string(item.Source))
	}
}

// TestSkills_TheCatalogueIsServed pins the endpoint and the resolution shape.
func TestSkills_TheCatalogueIsServed(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	listed := call(t, mux, http.MethodGet, "/ink/api/skills", token, "")
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())

	payload := decode(t, listed)
	available, isSlice := payload["available"].([]any)
	require.True(t, isSlice)
	assert.NotEmpty(t, available, "the catalogue must list the builtin skill")

	// A requested skill that does not exist must be REPORTED, not silently dropped.
	requested := call(t, mux, http.MethodGet, "/ink/api/skills?requested=does-not-exist", token, "")
	require.Equal(t, http.StatusOK, requested.Code)
	missing, isSlice := decode(t, requested)["missing"].([]any)
	require.True(t, isSlice)
	require.Len(t, missing, 1)
	assert.Equal(t, "does-not-exist", missing[0])
}

// TestSkills_OneSkillCarriesItsBody pins the single-skill endpoint, and that an
// unknown id is a 404 rather than an empty document.
func TestSkills_OneSkillCarriesItsBody(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)
	_, token := newTestUser(t, app, "author")

	registry := loadBuiltinSkills()
	require.NotEmpty(t, registry.List())
	first := registry.List()[0]

	fetched := call(t, mux, http.MethodGet, "/ink/api/skills/"+first.ID, token, "")
	require.Equal(t, http.StatusOK, fetched.Code, fetched.Body.String())

	payload := decode(t, fetched)
	assert.Equal(t, first.ID, payload["id"])
	assert.NotEmpty(t, payload["body"], "the body is the method and must be served")

	missing := call(t, mux, http.MethodGet, "/ink/api/skills/no-such-skill", token, "")
	assert.Equal(t, http.StatusNotFound, missing.Code)
}

// TestSkills_AnonymousCallersAreRefused pins that the catalogue is behind auth with
// the rest of the module.
func TestSkills_AnonymousCallersAreRefused(t *testing.T) {
	app := newTestApp(t)
	mux := mountTestModule(t, app)

	recorder := call(t, mux, http.MethodGet, "/ink/api/skills", "", "")
	assert.Equal(t, http.StatusUnauthorized, recorder.Code, recorder.Body.String())
}
