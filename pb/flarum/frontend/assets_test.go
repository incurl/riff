package frontend

import (
	"strings"
	"testing"
	"testing/fstest"
)

// assetsWith builds an Assets over an in-memory tree, so these tests do not
// depend on the frontend having been built (ui/dist is gitignored).
func assetsWith(files map[string]string) *Assets {
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	return &Assets{dist: fsys}
}

// TestAssets_URLChangesWhenTheBytesChange is THE regression test for the
// stale-bundle class.
//
// The asset URL used to carry the plugin's declared Version constant, so a
// rebuilt bundle kept its URL: Cloudflare cached it for four hours
// (max-age=14400) and the browser kept the old code. A frontend fix then
// looked like it had never been made — the server served the new bytes at
// the old URL and every reader ran the previous build. A tag-label event post
// rendering "[object Object]" survived its own fix that way.
//
// So the buster must be a function of the CONTENT. These two trees differ by
// one byte and must therefore produce different URLs.
func TestAssets_URLChangesWhenTheBytesChange(t *testing.T) {
	before := assetsWith(map[string]string{"plugins/tags/forum.js": "bundle v1"})
	after := assetsWith(map[string]string{"plugins/tags/forum.js": "bundle v2"})

	beforeURL := before.URL("/forum", "plugins/tags/forum.js")
	afterURL := after.URL("/forum", "plugins/tags/forum.js")

	if beforeURL == afterURL {
		t.Fatalf("the URL did not change when the bytes did: %s", beforeURL)
	}
	if !strings.HasPrefix(beforeURL, "/forum/assets/plugins/tags/forum.js?v=") {
		t.Errorf("unexpected URL shape: %s", beforeURL)
	}
}

// TestAssets_URLCarriesTheContentDigest pins the digest itself: stable across
// calls (it is memoized, and a buster that flickered per request would defeat
// every cache), different per file, and never the hand-kept version constant.
func TestAssets_URLCarriesTheContentDigest(t *testing.T) {
	assets := assetsWith(map[string]string{
		"forum.js":               "the core bundle",
		"plugins/tags/forum.js":  "the tags bundle",
		"plugins/likes/forum.js": "the likes bundle",
		"plugins/tags/style.css": "a stylesheet",
	})

	tags := assets.Digest("plugins/tags/forum.js")
	if tags == "" {
		t.Fatal("no digest for an embedded asset")
	}
	if len(tags) != 12 {
		t.Errorf("digest %q is not 12 characters", tags)
	}
	if tags == assets.Digest("forum.js") || tags == assets.Digest("plugins/likes/forum.js") {
		t.Error("two different files share a digest")
	}
	if again := assets.Digest("plugins/tags/forum.js"); again != tags {
		t.Errorf("digest is not stable: %q then %q", tags, again)
	}

	// The declared plugin versions are hand-kept constants ("1.0.0"); a
	// buster equal to one of those is the bug this test exists for.
	if tags == "1.0.0" {
		t.Error("the buster is the plugin's declared version, not the file's content")
	}

	want := "/forum/assets/plugins/tags/style.css?v=" + assets.Digest("plugins/tags/style.css")
	if got := assets.URL("/forum", "plugins/tags/style.css"); got != want {
		t.Errorf("URL = %q, want %q", got, want)
	}
}

// TestAssets_URLWithoutABuildHasNoQuery covers the fallback shell: there is
// no dist tree, so there is nothing to hash and the URL must carry no buster
// rather than a wrong one.
func TestAssets_URLWithoutABuildHasNoQuery(t *testing.T) {
	assets := &Assets{}

	if got := assets.Digest("forum.js"); got != "" {
		t.Errorf("digest without a build = %q, want empty", got)
	}
	if got, want := assets.URL("/forum", "forum.js"), "/forum/assets/forum.js"; got != want {
		t.Errorf("URL = %q, want %q", got, want)
	}
}

// TestAssets_URLForAMissingAssetHasNoQuery: an asset the tree does not carry
// must not advertise a buster it cannot back.
func TestAssets_URLForAMissingAssetHasNoQuery(t *testing.T) {
	assets := assetsWith(map[string]string{"forum.js": "the core bundle"})

	if got, want := assets.URL("/forum", "plugins/nope/forum.js"), "/forum/assets/plugins/nope/forum.js"; got != want {
		t.Errorf("URL = %q, want %q", got, want)
	}
}

// TestAssets_URLJoinsTheBasePathOnce: the mount path may arrive with or
// without a trailing slash, and the result must not double it.
func TestAssets_URLJoinsTheBasePathOnce(t *testing.T) {
	assets := assetsWith(map[string]string{"forum.js": "x"})

	withSlash := assets.URL("/forum/", "forum.js")
	withoutSlash := assets.URL("/forum", "forum.js")
	if withSlash != withoutSlash {
		t.Errorf("URL differs by the base path's trailing slash: %q vs %q", withSlash, withoutSlash)
	}
	if strings.Contains(strings.SplitN(withSlash, "?", 2)[0], "//") {
		t.Errorf("the URL carries a doubled slash: %s", withSlash)
	}
}
