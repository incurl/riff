package umbrella

import (
	"strings"

	"github.com/pocketbase/pocketbase/core"
	"google.golang.org/protobuf/encoding/protojson"

	apiv1 "github.com/incurl/riff/proto/gen/api/v1"
)

// Separator sits between the umbrella and the module's own title.
//
// It is `::` — the same pair the SPA uses (`web/src/lib/module-title.ts`), so a
// title composed on the server and one composed in the browser are identical
// strings.
const Separator = "::"

// settingsCollection and generalKey locate the setting.
//
// The memos module owns the row; this package only reads it, so the names are
// constants here rather than an import of `pb/connect` (which is a transport,
// not a settings store).
const (
	settingsCollection = "instance_settings"
	generalKey         = "GENERAL"
)

// Name returns the configured umbrella, trimmed, or "" when unset.
//
// A missing row, an unparsable payload or an app without the collection are all
// "" — a broken setting must not take three modules' titles down with it, and
// "no umbrella" is the correct answer when the setting cannot be read.
func Name(app core.App) string {
	if app == nil {
		return ""
	}

	row, err := app.FindFirstRecordByFilter(settingsCollection,
		"key = {:key}", map[string]any{"key": generalKey})
	if err != nil || row == nil {
		return ""
	}

	payload := []byte(row.GetString("payload"))
	if len(payload) == 0 {
		return ""
	}

	body := &apiv1.InstanceSetting_GeneralSetting{}
	if err := protojson.Unmarshal(payload, body); err != nil {
		return ""
	}

	return strings.TrimSpace(body.GetUmbrellaName())
}

// Compose renders one module title under the instance's umbrella.
func Compose(app core.App, title string) string {
	return ComposeWith(Name(app), title)
}

// ComposeWith is the pure composition rule.
//
//   - a blank umbrella leaves the title alone (and a blank title stays blank —
//     the caller decides what its module is called when nothing is set);
//   - a title that ALREADY starts with `{umbrella}::` is returned unchanged, so
//     a value that came back through a form (the wiki's branding page shows
//     what the server serves) cannot be prefixed twice on the next save.
func ComposeWith(name, title string) string {
	name = strings.TrimSpace(name)
	title = strings.TrimSpace(title)

	if name == "" {
		return title
	}
	if strings.HasPrefix(title, name+Separator) {
		return title
	}

	return name + Separator + title
}

// Strip removes the umbrella prefix from a value that is about to be STORED.
//
// It is the write-side half of [ComposeWith]: a form that was filled with the
// composed title (the wiki's branding field is the one that happens) must save
// the module's own name, or the next render prefixes it again and the saved
// value drifts one umbrella per visit.
func Strip(app core.App, title string) string {
	return StripWith(Name(app), title)
}

// StripWith is the pure form of [Strip].
func StripWith(name, title string) string {
	name = strings.TrimSpace(name)
	title = strings.TrimSpace(title)

	if name == "" {
		return title
	}
	if stripped, ok := strings.CutPrefix(title, name+Separator); ok {
		return strings.TrimSpace(stripped)
	}

	return title
}
