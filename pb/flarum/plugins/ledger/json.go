package ledger

import (
	"encoding/json"

	"github.com/pocketbase/pocketbase/tools/types"
)

// The JSON-column readers.
//
// A PocketBase JSON field arrives in several shapes depending on how the row
// was written and how it is being read: `types.JSONRaw` (raw JSON bytes) for
// a stored value, a plain `string` for one written by hand, a decoded Go
// value for one that came through the record API.
//
// **A READER THAT HANDLES ONLY ONE SHAPE READS EVERY ROW AS EMPTY**, and an
// empty read of a rule's excluded groups means the operator's exclusion
// silently applies to nobody. These helpers accept every shape the column
// can arrive as, which is the only way that failure does not happen.

// decodeJSONObject reads a JSON object column.
func decodeJSONObject(value any) map[string]any {
	switch typed := value.(type) {
	case types.JSONRaw:
		var out map[string]any
		_ = json.Unmarshal(typed, &out)
		return out
	case []byte:
		var out map[string]any
		_ = json.Unmarshal(typed, &out)
		return out
	case string:
		if typed == "" {
			return nil
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(typed), &out)
		return out
	case map[string]any:
		return typed
	default:
		return nil
	}
}

// decodeJSONStrings reads a JSON array-of-strings column.
func decodeJSONStrings(value any) []string {
	switch typed := value.(type) {
	case types.JSONRaw:
		var out []string
		_ = json.Unmarshal(typed, &out)
		return out
	case []byte:
		var out []string
		_ = json.Unmarshal(typed, &out)
		return out
	case string:
		if typed == "" {
			return nil
		}
		var out []string
		_ = json.Unmarshal([]byte(typed), &out)
		return out
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}
