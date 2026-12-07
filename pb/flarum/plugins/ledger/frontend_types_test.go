package ledger

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// The frontend's STORE TYPES must equal the server's RESOURCE TYPES.
//
// The store keys a resource by its EXACT type string, and it refuses one it
// has not been told about: `pushObject` throws "Pushing object of type `x`
// not allowed" and the whole response is DROPPED. The symptom is not an
// error in the browser — it is a page that renders empty, with a clean
// console and every request answering 200. That is the same silent class
// the gamification port shipped when `ranks` was a relationship whose
// resource never arrived.
//
// **THE TWO HALVES LIVE IN TWO LANGUAGES, SO NOTHING ELSE CHECKS THEM.**
// Go declares `TypeLedgerEntry = "ledger-entries"`; TypeScript declares
// `new Extend.Store().add('ledger-entries', LedgerEntry)`. A typo on either
// side compiles, builds and loads. This test reads the frontend SOURCE and
// requires the two to agree — the same technique the forum module uses for
// its group-id constants, which are also a cross-language contract.
func TestFrontend_TheStoreTypesMatchTheServerResourceTypes(t *testing.T) {
	storeTypes := frontendStoreTypes(t)

	// The three types the member-facing page actually loads through the
	// store. If a type is added to the page and not registered (or
	// registered and not declared on the server), this fails.
	require.ElementsMatch(t,
		[]string{TypeLedgerEntry, TypeLedgerFreeze, TypeLedgerPrivilege},
		storeTypes,
		"the frontend must register exactly the store types the page loads",
	)

	// And each of them is a DECLARED server type, not a literal somebody
	// typed into the frontend alone.
	declared := allLedgerTypes()
	for _, storeType := range storeTypes {
		require.True(t, slices.Contains(declared, storeType),
			"the frontend registers the store type %q, which no server constant declares", storeType)
	}
}

// TestFrontend_EveryServerTypeIsKebabCase pins the spelling.
//
// A camelCase type (`ledgerEntries`) works as well as a kebab one as long as
// BOTH sides say it, which is exactly why it is worth a rule: the forum's
// other plugin types are kebab (`leaderboard-entries`), and a type that
// looked different would read as a different kind of thing to the next
// person adding one.
func TestFrontend_EveryServerTypeIsKebabCase(t *testing.T) {
	kebab := regexp.MustCompile(`^ledger(-[a-z]+)+$`)

	for _, declared := range allLedgerTypes() {
		require.Regexp(t, kebab, declared,
			"a ledger resource type must be kebab-case and begin with `ledger-")
	}
}

// allLedgerTypes returns the resource types the server declares.
func allLedgerTypes() []string {
	return []string{
		TypeLedgerBalance,
		TypeLedgerEntry,
		TypeLedgerFreeze,
		TypeLedgerLevel,
		TypeLedgerEntitlement,
		TypeLedgerPrivilege,
		TypeLedgerRedemption,
		TypeLedgerAdjustment,
		TypeLedgerBatchAdjustment,
		TypeLedgerReversal,
		TypeLedgerAward,
		TypeLedgerReconciliation,
		TypeLedgerRule,
		TypeLedgerLevelDefinition,
		TypeLedgerAuditLog,
		TypeLedgerSummary,
	}
}

// frontendStoreTypes reads the `Extend.Store().add('…')` calls out of the
// frontend's forum bundle source.
func frontendStoreTypes(t *testing.T) []string {
	t.Helper()

	source := readFrontendSource(t, filepath.Join("frontend", "packages", "plugins", "ledger", "js", "forum.js"))

	matches := regexp.MustCompile(`\.add\('(ledger-[a-z-]+)'`).FindAllStringSubmatch(source, -1)

	require.NotEmpty(t, matches, "the forum bundle registers no store types; the page would render empty")

	types := make([]string, 0, len(matches))
	for _, match := range matches {
		types = append(types, match[1])
	}

	return types
}

// readFrontendSource reads a file from the repository's frontend tree.
//
// The repository's root is found by walking up from the test's working
// directory (the package directory) until the frontend tree is visible,
// because `go test` runs a package's tests with the package as the working
// directory.
func readFrontendSource(t *testing.T, relative string) string {
	t.Helper()

	dir, err := os.Getwd()
	require.NoError(t, err)

	for depth := 0; depth < 8; depth++ {
		candidate := filepath.Join(dir, relative)

		if contents, statErr := os.ReadFile(candidate); statErr == nil {
			return string(contents)
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}

	t.Fatalf("could not find %q above the package directory", relative)

	return ""
}

// TestFrontend_TheAdminBundleRegistersEverySettingTheServerReads pins the
// admin form against the server's own keys.
//
// **A SETTING KEY IS A CROSS-LANGUAGE IDENTIFIER.** The Go side declares each
// one (`SettingLedgerEnabled` and the eight in `privilegeCatalogue`), reads it
// with `readIntSetting`, and `settings_contract_test.go` fails the build if a
// declared key has no reader. But nothing on the server can see the ADMIN
// BUNDLE — so a key mistyped there is a setting the operator saves under a
// name the server never reads: the form shows a value, the forum keeps using
// the default, and both look correct.
//
// This reads the bundle's SOURCE, which is why every key in `admin.js` has to
// be a COMPLETE LITERAL. A key assembled as `'riff-ledger.cost_' + name`
// cannot be found by a grep and its half cannot be checked — the failure
// class AGENTS.md records for the lock and sticky buttons.
func TestFrontend_TheAdminBundleRegistersEverySettingTheServerReads(t *testing.T) {
	source := readFrontendSource(t, filepath.Join("frontend", "packages", "plugins", "ledger", "js", "admin.js"))

	// The keys the SERVER reads, taken from the declarations themselves so
	// this test cannot drift from them.
	keys := []string{SettingLedgerEnabled}
	for _, entry := range privilegeCatalogue {
		keys = append(keys, entry.costSetting, entry.daysSetting)
	}

	for _, key := range keys {
		require.Contains(t, source, "'"+key+"'",
			"the admin bundle does not register %q as a literal setting key: an operator's save would write a key no reader consults", key)
	}
}
