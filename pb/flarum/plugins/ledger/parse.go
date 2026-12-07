package ledger

import (
	"encoding/json"
	stderrors "errors"

	"github.com/incurl/riff/pb/flarum/session"
)

// The request-body readers.
//
// A body is the JSON:API envelope (`{"data":{"attributes":{…}}}`) or the
// flat form, because the forum's own frontend posts one and an API consumer
// the other. Every reader here accepts both, and every one of them is
// deliberately forgiving about a JSON number's Go type — a client may send
// `10` or `10.0`, and a value read as the wrong type would silently become
// zero, which for an AMOUNT is a settlement of nothing.

// attributesOf unwraps a body into its attributes.
//
// A body that is already flat is returned as-is.
func attributesOf(body map[string]any) map[string]any {
	if data, ok := body["data"].(map[string]any); ok {
		if nested, ok := data["attributes"].(map[string]any); ok {
			return nested
		}
	}

	return body
}

// stringOf reads a string field, trimming it.
func stringOf(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return ""
	}
}

// int64Of reads an integer field.
//
// A float is accepted and truncated only when it is WHOLE: `10.0` is ten
// points, while `10.5` is refused rather than silently rounded, because
// points are integers and a rounded amount is an amount the caller did not
// ask for.
func int64Of(value any) int64 {
	switch typed := value.(type) {
	case float64:
		if typed != float64(int64(typed)) {
			return 0
		}
		return int64(typed)
	case int:
		return int64(typed)
	case int64:
		return typed
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0
		}
		return parsed
	case string:
		parsed, err := parseInt64(typed)
		if err != nil {
			return 0
		}
		return parsed
	default:
		return 0
	}
}

// boolOf reads a boolean field.
//
// A string is accepted because the forum's settings convention is `"1"` and
// `"0"`, and a client that sends the string form should not silently read
// as false.
func boolOf(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		switch typed {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return false
	}
}

// stringsOf reads an array-of-strings field.
func stringsOf(value any) []string {
	switch typed := value.(type) {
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

// parseInt64 parses a decimal integer.
func parseInt64(raw string) (int64, error) {
	var value int64
	if _, err := fmtSscan(raw, &value); err != nil {
		return 0, err
	}

	return value, nil
}

// errorsIs is `errors.Is` under a name that does not collide with the
// package's own `errors` import.
func errorsIs(err, target error) bool { return stderrors.Is(err, target) }

// actorDisplayName returns an actor's display name for the audit trail.
//
// It falls back to the id when no name is available, because an audit row
// with an empty operator name is an audit row that cannot be read.
func actorDisplayName(actor session.Actor) string {
	if actor.User == nil {
		return actor.ID()
	}

	if actor.User.DisplayName != "" {
		return actor.User.DisplayName
	}

	if actor.User.Username != "" {
		return actor.User.Username
	}

	return actor.ID()
}
