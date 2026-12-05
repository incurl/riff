package miniflux

import (
	"encoding/json"

	"github.com/pocketbase/pocketbase/tools/types"
)

// decodeJSONObject decodes a stored JSON object from every shape the column can
// take.
//
// A PocketBase JSON field is NOT a map[string]any when it is read back: a row
// that came from a query arrives as `types.JSONRaw` (raw bytes), while a row
// that was just written in memory arrives already decoded. A reader that only
// handles one of those shapes reads the other as empty — which is exactly how a
// saved setting "does not stick" while every write looks correct. See
// pb/flarum/repository's decodePreferences, which documents the same trap.
func decodeJSONObject(raw any) (map[string]any, error) {
	switch value := raw.(type) {
	case types.JSONRaw:
		return unmarshalObject(value)
	case []byte:
		return unmarshalObject(value)
	case string:
		return unmarshalObject([]byte(value))
	case map[string]any:
		return value, nil
	default:
		// Anything else (a number, a list) is not a settings payload.
		return nil, nil
	}
}

// unmarshalObject decodes JSON bytes into an object.
func unmarshalObject(data []byte) (map[string]any, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	return object, nil
}
