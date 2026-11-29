package connect

import (
	"strings"
	"unicode/utf8"

	"context"
	"encoding/json"
	"errors"

	"github.com/pocketbase/pocketbase/core"

	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// recordToMemo converts a PocketBase `memos` record to the
// Memos `Memo` proto. The translation handles the field-name
// differences and embeds creator/space resource names in the
// Memos canonical form ("users/{username}" and "spaces/{uid}").
//
// The proto carries several derived collections, and the React
// client reads all of them off the Memo it receives:
//
//	reactions   — MemoReactionListView matches them against the
//	              signed-in user to highlight the buttons it has
//	              already pressed.
//	relations   — the editor (fromMemo) round-trips REFERENCE
//	              relations through the composer.
//	attachments — the editor round-trips the memo's
//	              attachments the same way.
//	parent      — the reaction view refetches a comment's parent
//	              when a comment reaction changes.
//	space       — the editor decides whether it is posting into a
//	              Space from this field.
//	payload     — server-computed property envelope (and the empty
//	              Location shell) populated by the memos save hook.
//	              See pb/hooks/memos.go for the column-side writer.
//
// Each of these costs one extra query per memo, which the feed can
// afford while it is small; a batched pre-join is the natural next
// step if list latency starts to matter.
func recordToMemo(ctx context.Context, app core.App, rec *core.Record) *v1.Memo {
	return recordToMemoWith(ctx, app, rec, nil)
}

// recordToMemoWith is the projection, with the page's batched child rows.
//
// The prefetch is nil on the single-memo paths (GetMemo, the export, the
// importer), where reading one memo's children directly is one query each — the
// same cost the batch would have saved.
func recordToMemoWith(ctx context.Context, app core.App, rec *core.Record, prefetch *memoPrefetch) *v1.Memo {
	if rec == nil {
		return nil
	}
	username := lookupUsername(app, rec.GetString("author"))

	memo := &v1.Memo{
		Name:        "memos/" + rec.Id,
		State:       stateToProto(rec.GetString("state")),
		Creator:     "users/" + username,
		CreateTime:  timestampToProto(rec.GetDateTime("created")),
		UpdateTime:  timestampToProto(rec.GetDateTime("updated")),
		Content:     validUTF8(rec.GetString("content")),
		Visibility:  visibilityToProto(rec.GetString("visibility")),
		Tags:        rec.GetStringSlice("tags"),
		Snippet:     snippetOf(rec.GetString("content"), 120),
		Pinned:      rec.GetBool("pinned"),
		Reactions:   prefetch.reactionsFor(app, rec.Id),
		Relations:   prefetch.relationsFor(app, rec.Id),
		Attachments: prefetch.attachmentsFor(ctx, app, rec.Id),
	}

	// The space is PRIVATE (see migration 1930000003), so the
	// relation is emitted only for a viewer who is an ACTIVE member
	// of it. The memo's own visibility is unaffected: a PUBLIC memo
	// in a private space stays public, it just does not advertise
	// which space it lives in.
	if spaceID := rec.GetString("space"); spaceID != "" {
		if spaceVisibleToViewer(ctx, app, spaceID) {
			if uid := lookupSpaceUID(app, spaceID); uid != "" {
				space := "spaces/" + uid
				memo.Space = &space
			}
		}
	}
	if parentID := prefetch.parentFor(app, rec.Id); parentID != "" {
		parent := "memos/" + parentID
		memo.Parent = &parent
	}
	// payload is the union of two columns: the
	// pre-existing `payload` JSON column carries
	// the property/location envelope; the new
	// `sketch` JSON column carries the PO-33
	// sketch sub-object. The proto path always
	// returns a populated envelope when the
	// memo carries any of those shapes — even
	// when the `payload` column is null and
	// only `sketch` is set.
	//
	// `memoPayloadFromRecord` already overlays
	// the sketch sub-object from the new column
	// when the `payload` column is non-null, so
	// the union case is a single read. The
	// else branch synthesises a fresh envelope
	// from just the sketch for the path where
	// `payload` is null and `sketch` is set.
	if payload := memoPayloadFromRecord(rec); payload != nil {
		memo.Payload = payload
	} else if sketch := memoSketchFromRecord(rec); sketch != nil {
		memo.Payload = &v1.MemoPayload{Sketch: sketch}
	}
	return memo
}

// memoPayloadFromRecord reads the `memos.payload` JSON column and
// decodes it into the upstream-shaped `MemoPayload` envelope. The
// column is written by the save hook in pb/hooks/memos.go; an empty
// or missing payload returns nil so the proto field stays unset
// (and clients reading the legacy flat `property`/`location` fields
// keep working unchanged).
//
// `Location` is left at its zero value for now: the column stores
// an empty shell, and riff has no geo feature to populate it with.
// The shape still matches the upstream proto so a future geo
// migration only has to populate the existing object.
//
// The PO-33 `SketchPayload` sub-object used to live in
// `payload.sketch`. The 1860xxx series moved it to the
// dedicated `memos.sketch` JSON column; the
// `recordToMemo` path now populates `MemoPayload.sketch`
// from there, and `payload.sketch` is a legacy read-
// only fallback. New writes go to the new column;
// the save hook and the PO-33 upload handler no
// longer set the `payload.sketch` sub-object.
func memoPayloadFromRecord(rec *core.Record) *v1.MemoPayload {
	raw := rec.Get("payload")
	if raw == nil {
		return nil
	}
	// PocketBase returns the JSON value as a generic `any` after
	// round-tripping through the JSON column. Accept the two
	// shapes we have actually seen in tests:
	//   - a Go struct (when we just wrote it via e.Record.Set),
	//   - a []byte (when the record came back from disk).
	var asStruct struct {
		Property struct {
			HasLink            bool   `json:"has_link"`
			HasTaskList        bool   `json:"has_task_list"`
			HasCode            bool   `json:"has_code"`
			HasIncompleteTasks bool   `json:"has_incomplete_tasks"`
			Title              string `json:"title"`
		} `json:"property"`
		Location struct {
			Placeholder string  `json:"placeholder"`
			Latitude    float64 `json:"latitude"`
			Longitude   float64 `json:"longitude"`
		} `json:"location"`
	}
	if err := decodePayload(raw, &asStruct); err != nil {
		return nil
	}
	out := &v1.MemoPayload{
		Property: &v1.MemoPayload_Property{
			HasLink:            asStruct.Property.HasLink,
			HasTaskList:        asStruct.Property.HasTaskList,
			HasCode:            asStruct.Property.HasCode,
			HasIncompleteTasks: asStruct.Property.HasIncompleteTasks,
			Title:              asStruct.Property.Title,
		},
		Location: &v1.Location{
			Placeholder: asStruct.Location.Placeholder,
			Latitude:    asStruct.Location.Latitude,
			Longitude:   asStruct.Location.Longitude,
		},
	}
	if sk := memoSketchFromRecord(rec); sk != nil {
		out.Sketch = sk
	}
	return out
}

// decodePayload accepts the same two input shapes
// the previous inline switch did (raw bytes, or a
// Go struct that needs to be re-marshalled) and
// unmarshals into dst. Returning an error leaves
// the caller to map it to a nil envelope; the
// caller never needs the error string.
func decodePayload(raw any, dst any) error {
	switch v := raw.(type) {
	case []byte:
		if len(v) == 0 || string(v) == "null" {
			return errEmptyPayload
		}
		return json.Unmarshal(v, dst)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if len(b) == 0 || string(b) == "null" {
			return errEmptyPayload
		}
		return json.Unmarshal(b, dst)
	}
}

// errEmptyPayload is the sentinel for "payload
// column is null/empty/JSON null". A typed
// error makes the early-return path explicit and
// testable.
var errEmptyPayload = errors.New("empty payload")

// memoReactions loads the reactions attached to a memo.
func memoReactions(app core.App, memoID string) []*v1.Reaction {
	rows, err := app.FindRecordsByFilter("reactions",
		"memo={:id}", "", 0, 0, map[string]any{"id": memoID})
	if err != nil {
		return nil
	}
	out := make([]*v1.Reaction, 0, len(rows))
	for _, r := range rows {
		out = append(out, recordToReaction(app, memoID, r))
	}
	return out
}

// recordToReaction converts a `reactions` row to a Reaction proto. The
// resource name embeds the parent memo so the client can pass it
// straight back to DeleteMemoReaction.
func recordToReaction(app core.App, memoID string, rec *core.Record) *v1.Reaction {
	if rec == nil {
		return nil
	}
	username := lookupUsername(app, rec.GetString("user"))
	return &v1.Reaction{
		Name:         "memos/" + memoID + "/reactions/" + rec.Id,
		Creator:      "users/" + username,
		ReactionType: rec.GetString("emoji"),
		CreateTime:   timestampToProto(rec.GetDateTime("created")),
	}
}

// memoReferenceRelations loads the REFERENCE relations a memo owns.
// COMMENT relations model replies and surface as the memo's parent
// instead, so they are excluded here.
func memoReferenceRelations(app core.App, memoID string) []*v1.MemoRelation {
	rows, err := app.FindRecordsByFilter("memo_relations",
		"memo={:id} && type='REFERENCE'", "", 0, 0, map[string]any{"id": memoID})
	if err != nil {
		return nil
	}
	out := make([]*v1.MemoRelation, 0, len(rows))
	for _, r := range rows {
		out = append(out, recordToMemoRelation(app, r))
	}
	return out
}

// recordToMemoRelation converts a `memo_relations` row to the proto
// shape. Both endpoints are reported by resource name, with the
// target's snippet filled in so the editor can preview the link.
func recordToMemoRelation(app core.App, rec *core.Record) *v1.MemoRelation {
	if rec == nil {
		return nil
	}
	memoID := rec.GetString("memo")
	relatedID := rec.GetString("related_memo")
	return &v1.MemoRelation{
		Memo:        &v1.MemoRelation_Memo{Name: "memos/" + memoID},
		RelatedMemo: &v1.MemoRelation_Memo{Name: "memos/" + relatedID, Snippet: memoSnippet(app, relatedID)},
		Type:        relationTypeToProto(rec.GetString("type")),
	}
}

// relationTypeToProto maps our stored relation type to the proto enum.
func relationTypeToProto(t string) v1.MemoRelation_Type {
	switch t {
	case "REFERENCE":
		return v1.MemoRelation_REFERENCE
	case "COMMENT":
		return v1.MemoRelation_COMMENT
	default:
		return v1.MemoRelation_TYPE_UNSPECIFIED
	}
}

// memoParentID returns the id of the memo this memo is a comment on,
// or "" when it is a top-level memo.
func memoParentID(app core.App, memoID string) string {
	rows, err := app.FindRecordsByFilter("memo_relations",
		"memo={:id} && type='COMMENT'", "", 1, 0, map[string]any{"id": memoID})
	if err != nil || len(rows) == 0 {
		return ""
	}
	return rows[0].GetString("related_memo")
}

// memoAttachments loads the attachment rows hanging off a
// memo and presents them as the flat Attachment list the
// proto expects. The unified `attachments` collection
// stores one row per file, so a single filter is enough;
// the SPA sees a single ordered list regardless of the
// underlying file kind.
func memoAttachments(ctx context.Context, app core.App, memoID string) []*v1.Attachment {
	origin := requestOriginFromContext(ctx)
	out := []*v1.Attachment{}

	rows, err := app.FindRecordsByFilter("attachments",
		"memo={:id}", "-created", 0, 0, map[string]any{"id": memoID})
	if err == nil {
		for _, r := range rows {
			if a := resourceToAttachmentWithOrigin(app, r, origin); a != nil {
				out = append(out, a)
			}
		}
	}

	return out
}

// memoSnippet returns a short plain-text preview of a memo's content.
func memoSnippet(app core.App, memoID string) string {
	rec, err := app.FindRecordById("memos", memoID)
	if err != nil {
		return ""
	}
	return snippetOf(rec.GetString("content"), 120)
}

// visibilityToProto maps a PocketBase visibility string to
// the proto enum. Unknown values map to UNSPECIFIED.
func visibilityToProto(v string) v1.Visibility {
	switch v {
	case "PRIVATE":
		return v1.Visibility_PRIVATE
	case "PROTECTED":
		return v1.Visibility_PROTECTED
	case "PUBLIC":
		return v1.Visibility_PUBLIC
	case "SPACE":
		return v1.Visibility_SPACE
	default:
		return v1.Visibility_VISIBILITY_UNSPECIFIED
	}
}

// visibilityFromProto is the reverse map. Returns "" if the
// visibility is UNSPECIFIED.
func visibilityFromProto(v v1.Visibility) string {
	switch v {
	case v1.Visibility_PRIVATE:
		return "PRIVATE"
	case v1.Visibility_PROTECTED:
		return "PROTECTED"
	case v1.Visibility_PUBLIC:
		return "PUBLIC"
	case v1.Visibility_SPACE:
		return "SPACE"
	default:
		return ""
	}
}

// stateToProto maps a PocketBase state string to the
// proto enum. The empty string (pre-migration-1840000006
// rows) maps to NORMAL so the proto keeps the existing
// "every memo is NORMAL" invariant for back-compat
// reads. Unknown future values map to UNSPECIFIED so a
// new state added to the column does not silently look
// like NORMAL to a client that has not been updated.
func stateToProto(s string) v1.State {
	switch s {
	case "", "NORMAL":
		return v1.State_NORMAL
	case "ARCHIVED":
		return v1.State_ARCHIVED
	case "DRAFT":
		return v1.State_DRAFT
	case "HIDDEN":
		return v1.State_HIDDEN
	default:
		return v1.State_STATE_UNSPECIFIED
	}
}

// stateFromProto is the reverse map. UNSPECIFIED maps to
// NORMAL so a request that omits the state on update
// does not blank the column. Used by the lifecycle
// RPCs (PublishSketch, ArchiveSketch) which set the
// state explicitly.
func stateFromProto(s v1.State) string {
	switch s {
	case v1.State_NORMAL:
		return "NORMAL"
	case v1.State_ARCHIVED:
		return "ARCHIVED"
	case v1.State_DRAFT:
		return "DRAFT"
	case v1.State_HIDDEN:
		return "HIDDEN"
	default:
		return "NORMAL"
	}
}

// validUTF8 returns s unchanged when it is valid UTF-8, and otherwise
// replaces the invalid bytes with U+FFFD.
//
// A memo whose stored `content` is not valid UTF-8 makes the whole
// ListMemos response unmarshalable: protojson refuses to marshal a
// string field that is not valid UTF-8 ("string field contains invalid
// UTF-8"), so one bad row turns the entire feed into a 500 for every
// reader. The bytes can reach the database through a path that does
// not validate them — the ZIP import reads raw archive bytes — and
// PocketBase does not validate text fields on save.
//
// Sanitising on the way out keeps a bad row from poisoning the feed.
// The stored bytes are left alone: repairing them in place would
// rewrite the user's data, and the row is still readable, just not
// renderable as text.
func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, string(utf8.RuneError))
}

// snippetOf returns the first n bytes of content, trimmed at a word
// boundary if possible, on a rune boundary so the result is always
// valid UTF-8.
func snippetOf(content string, n int) string {
	// Sanitise first: a short content is returned verbatim, so an
	// invalid byte would otherwise survive into the snippet.
	content = validUTF8(content)
	if len(content) <= n {
		return content
	}
	// Cut on a *rune* boundary, not a byte boundary. A byte cut can
	// land in the middle of a multi-byte character and leave a lone
	// continuation byte in the result, which is not valid UTF-8.
	// protojson refuses to marshal an invalid string, so the whole
	// ListMemos response became a 500:
	//
	//	marshal message: string field contains invalid UTF-8
	//
	// A memo whose 120th byte falls inside a Cyrillic, CJK or emoji
	// character is enough to trigger it — and only *some* memos are
	// affected, which is why it looked intermittent.
	cut := content
	if len(content) > n {
		cut = content[:n]
		// Walk back to the start of the rune the cut landed in.
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
	}
	if idx := lastSpace(cut); idx > n/2 {
		cut = cut[:idx]
	}
	return cut + "…"
}

func lastSpace(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ' ' || s[i] == '\n' || s[i] == '\t' {
			return i
		}
	}
	return -1
}
