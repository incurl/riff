package hooks

import (
	"encoding/json"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// forumProfilesCollection is the forum module's profile table.
//
// The name is written out rather than imported: this package sits BELOW the
// forum (the forum depends on `notifications`, never the reverse), so the only
// thing it may know is a collection name and a key format. Both are documented
// in `pb/flarum/repository`: the default prefix is `forum_`, and a preference
// key is `notify_{kind}_{channel}`.
const forumProfilesCollection = "forum_user_profiles"

// notificationEmailAllowed reports whether the receiver wants EMAIL for this
// notification kind.
//
// The forum stores one preference per kind and channel
// (`notify_postLiked_email`, upstream's `NotificationGrid::preferenceKey`) in
// the shared profile row, and the settings page writes that key. A reader that
// only checked the ALERT key would email everybody who turned email off.
//
// The lookup is BEST-EFFORT and defaults to true: the profile collection
// belongs to the forum module, this package is below it, and a memos
// notification kind has no forum preference at all. A missing collection, a
// missing profile and a missing key all mean "on", which is the forum's own
// default and the only answer that cannot silently drop mail.
func notificationEmailAllowed(app core.App, userID, kind string) bool {
	if app == nil || userID == "" || kind == "" {
		return true
	}

	collection, err := app.FindCollectionByNameOrId(forumProfilesCollection)
	if err != nil {
		return true
	}

	record, err := app.FindFirstRecordByFilter(collection,
		"user = {:user}", map[string]any{"user": userID})
	if err != nil || record == nil {
		return true
	}

	preferences := record.Get("preferences")
	key := "notify_" + kind + "_email"

	switch typed := preferences.(type) {
	case map[string]any:
		return preferenceEnabled(typed[key])
	default:
		// The `preferences` column is a JSON field, so it arrives as
		// `types.JSONRaw` (raw bytes) rather than a map. A reader that only
		// handled the map would read every profile as having no preferences —
		// the same trap the forum's own repository documents.
		raw := strings.TrimSpace(record.GetString("preferences"))
		if raw == "" || raw == "null" {
			return true
		}
		if !strings.Contains(raw, `"`+key+`"`) {
			return true
		}

		return jsonBoolForKey(raw, key)
	}
}

// preferenceEnabled interprets a stored preference value.
//
// A boolean arrives as a bool from a decoded map, but a client may have written
// it as a string or a number; anything unrecognised is "on".
func preferenceEnabled(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != "" && typed != "0" && typed != "false"
	case float64:
		return typed != 0
	default:
		return true
	}
}

// jsonBoolForKey reads one boolean out of a raw JSON object, without pulling in
// the whole profile model for a single preference.
func jsonBoolForKey(raw, key string) bool {
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return true
	}
	value, ok := decoded[key]
	if !ok {
		return true
	}
	return preferenceEnabled(value)
}
