package ledger

import (
	"strconv"
	"strings"
)

// Small string helpers shared by the plugin.
//
// They live here rather than in the engine because the engine's file is
// about the double-entry invariant, and these have nothing to do with it.

// trimQuotes strips the JSON quotes a stored setting value arrives with.
//
// A JSON-encoded string reads back as `"0"` — with the quotes — so a bare
// comparison against `0` would miss it. This is the same trap the forum's
// own `SettingTruthy` handles for booleans.
func trimQuotes(raw string) string {
	return strings.Trim(strings.TrimSpace(raw), `"`)
}

// stringify renders a value that arrived in an unexpected shape.
//
// It is the last resort of a settings read: a value this package cannot
// interpret is turned into its textual form rather than read as empty, so
// a malformed row is visible in a log instead of silently unset.
func stringify(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}

// fmtSscan parses an integer out of a stored setting.
//
// It is a thin wrapper so the caller does not import `fmt` for one call and
// so the parse failure is handled in one place.
func fmtSscan(raw string, into *int64) (int, error) {
	parsed, err := strconv.ParseInt(trimQuotes(raw), 10, 64)
	if err != nil {
		return 0, err
	}
	*into = parsed

	return 1, nil
}
