// memo_export.go implements the ExportMemos RPC. The
// handler writes a Memos export archive (a ZIP) to an
// in-memory buffer and returns it as a google.api.HttpBody
// with the vendor media type. The archive shape, the
// safe-filename mapping, the JSON wire format, and the
// manifest schema are documented in
// docs/design/memos-export-format.md; the helpers in
// memo_export_format.go own the format-orthogonal bits.
//
// Export rules (per the design):
//
//   - The exporter writes only memos the requesting user
//     created and attachments linked to them. No admin
//     bypass exists.
//   - The archive names its own scope; the request's
//     `name` field is used only to confirm the caller is
//     the user being exported.
//   - An exporter that has no memos writes a valid empty
//     archive so a round-trip ImportMemos run is
//     idempotent.
//
// Out of scope (per the design's "Deferred design" list):
//
//   - INSTANCE and SPACE scopes.
//   - Soft-deleted memos.
//   - Reactions beyond storing the username and the
//     emoji, because Memos 0.31 stores them in a
//     separate collection and a fully round-tripping
//     reaction is a separate piece of work.
package connect

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	stderrors "errors"

	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/pkg/errors"

	"connectrpc.com/connect/v2"
	"github.com/pocketbase/pocketbase/core"

	httpbody "google.golang.org/genproto/googleapis/api/httpbody"

	"github.com/incurl/riff/internal/version"
	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// ExportMemos writes every memo the user created, with
// comments, archived memos, and attachment files, as a
// Memos export file (a ZIP file, see
// docs/design/memos-export-format.md). Only the user may
// export their own memos. The body is the archive;
// content_type is its media type.
func (s *UserServer) ExportMemos(ctx context.Context, req *v1.ExportMemosRequest) (*httpbody.HttpBody, error) {
	username := creatorUsername(req.GetName())
	if username == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "name is required")
	}

	caller := CurrentUser(ctx)
	if caller == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "authentication required")
	}
	// Only the user may export their own memos. The
	// design rejects an admin bypass explicitly.
	if caller.GetString("username") != username {
		return nil, connect.NewError(connect.CodePermissionDenied, "only the user may export their own memos")
	}

	// Build the archive in memory, under a HARD ceiling.
	//
	// The ceiling used to be a comment ("bounded by the same 256 MiB cap
	// as an import") with nothing behind it: the archive is a
	// `bytes.Buffer` that grows to whatever the user's attachments add up
	// to, and the response is then a single in-memory `HttpBody`. On a
	// 256 MB machine a user with a few hundred megabytes of attachments
	// could therefore allocate the whole cgroup and get the process
	// OOM-killed — an export of one's OWN data, no privilege required,
	// and the failure leaves no error to log.
	//
	// The writer below is wrapped so the cap is enforced as the archive is
	// built rather than checked afterwards (checking afterwards would mean
	// the allocation had already happened). A real install that blows past
	// this must stream the export; the design doc says as much.
	//
	// The ceiling is the import cap, so a round-trip (export then import)
	// is always possible.
	buf := &bytes.Buffer{}
	w := zip.NewWriter(&cappedWriter{w: buf, limit: exportMaxArchiveBytes})
	now := time.Now().UTC()

	// Load every memo the user created.
	memoRecords, err := s.app.FindRecordsByFilter(
		"memos",
		"author.username={:u}",
		"created",
		0, 0,
		map[string]any{"u": username},
	)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error())
	}

	// Step 1: per-memo records and content. A single
	// pass keeps the manifest's counts in sync with the
	// entries we actually wrote. The manifest is written
	// last so its counts are accurate.
	totalAttachments := 0
	for _, memoRec := range memoRecords {
		attachments, err := s.writeMemoToArchive(w, memoRec, username, now)
		if err != nil {
			_ = w.Close()
			if stderrors.Is(err, errExportTooLarge) {
				return nil, connect.NewError(connect.CodeResourceExhausted,
					fmt.Sprintf("the export exceeds the %d byte archive ceiling; export fewer memos or smaller attachments", exportMaxArchiveBytes))
			}
			return nil, connect.NewError(connect.CodeInternal, errors.Wrapf(err, "write memo %s", memoRec.Id).Error())
		}
		totalAttachments += attachments
	}

	// Step 2: write the manifest last.
	manifest := exportManifest{
		Format:        memoExportFormat,
		FormatVersion: memoExportFormatVersion,
		Generator:     exportGenerator{Name: generatorName, Version: version.Version},
		ExportTime:    rfc3339UTC(now),
		Scope: exportScope{
			Kind: "USER",
			User: exportUser{
				Username:    username,
				DisplayName: caller.GetString("display_name"),
			},
		},
		Counts: exportCounts{
			Memos:       len(memoRecords),
			Attachments: totalAttachments,
		},
	}
	manifestBytes, err := encodeManifest(manifest)
	if err != nil {
		_ = w.Close()
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("encode manifest: %w", err).Error())
	}
	mh := &zip.FileHeader{
		Name:     "manifest.json",
		Method:   zip.Deflate,
		Modified: now,
	}
	mw, err := w.CreateHeader(mh)
	if err != nil {
		_ = w.Close()
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("create manifest: %w", err).Error())
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		_ = w.Close()
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("write manifest: %w", err).Error())
	}

	if err := w.Close(); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("close archive: %w", err).Error())
	}

	return &httpbody.HttpBody{
		ContentType: memoExportMediaType,
		Data:        buf.Bytes(),
	}, nil
}

// writeMemoToArchive writes the memo record, content
// file, and any linked attachments to w. Returns the
// number of attachments written so the manifest can
// carry an accurate count.
func (s *UserServer) writeMemoToArchive(w *zip.Writer, memoRec *core.Record, username string, exportTime time.Time) (int, error) {
	uid := memoRec.Id

	// `state` is always NORMAL today (the design defers
	// `ARCHIVED` and `DELETED`); `pinned` defaults to
	// false. We still write the fields so the JSON
	// shape matches the design and a future riff
	// release that adds the columns is a one-liner.
	record := exportMemoRecord{
		UID:         uid,
		Creator:     username,
		CreateTime:  rfc3339UTC(memoRec.GetDateTime("created").Time()),
		UpdateTime:  rfc3339UTC(memoRec.GetDateTime("updated").Time()),
		State:       "NORMAL",
		Visibility:  memoVisibilityToString(memoRec.GetString("visibility")),
		Pinned:      false,
		ContentPath: fmt.Sprintf("memos/%s.md", uid),
	}
	if tags := memoRec.GetStringSlice("tags"); len(tags) > 0 {
		record.Tags = append([]string(nil), tags...)
	}
	if loc := readLocation(memoRec); loc != nil {
		record.Location = loc
	}
	if spaceID := memoRec.GetString("space"); spaceID != "" {
		if spaceRec, err := s.app.FindRecordById("spaces", spaceID); err == nil {
			record.Space = &exportSpaceRef{
				UID:   spaceRec.GetString("uid"),
				Title: spaceRec.GetString("title"),
			}
		}
	}

	if parent, ok := memoParentUID(s.app, memoRec); ok {
		record.Parent = parent
	}
	if rels, err := memoReferenceUIDs(s.app, memoRec); err == nil && len(rels) > 0 {
		for _, r := range rels {
			record.Relations = append(record.Relations, exportRelation{Type: "REFERENCE", Memo: r})
		}
	}

	attachments, err := s.collectAttachments(memoRec)
	if err != nil {
		return 0, fmt.Errorf("collect attachments: %w", err)
	}
	for _, a := range attachments {
		att, err := s.writeAttachmentToArchive(w, a, exportTime)
		if err != nil {
			return 0, fmt.Errorf("write attachment %s: %w", a.UID, err)
		}
		record.Attachments = append(record.Attachments, att)
	}

	recordBytes, err := encodeMemoRecord(record)
	if err != nil {
		return 0, fmt.Errorf("encode memo record: %w", err)
	}
	recHeader := &zip.FileHeader{
		Name:     fmt.Sprintf("memos/%s.json", uid),
		Method:   zip.Deflate,
		Modified: exportTime,
	}
	recWriter, err := w.CreateHeader(recHeader)
	if err != nil {
		return 0, fmt.Errorf("create memo record: %w", err)
	}
	if _, err := recWriter.Write(recordBytes); err != nil {
		return 0, fmt.Errorf("write memo record: %w", err)
	}

	content := memoRec.GetString("content")
	contentHeader := &zip.FileHeader{
		Name:     fmt.Sprintf("memos/%s.md", uid),
		Method:   zip.Deflate,
		Modified: exportTime,
	}
	contentWriter, err := w.CreateHeader(contentHeader)
	if err != nil {
		return 0, fmt.Errorf("create content file: %w", err)
	}
	if _, err := contentWriter.Write([]byte(content)); err != nil {
		return 0, fmt.Errorf("write content file: %w", err)
	}

	return len(record.Attachments), nil
}

// attachmentRef is the in-memory shape the export
// pipeline uses to write a single attachment to the
// archive.
type attachmentRef struct {
	UID      string
	Filename string
	MimeType string
	File     *core.Record
	// Collection is the source collection name.
	Collection string
	// MediaMetadata is the JSON-encoded media_metadata
	// column the attachment hook wrote.
	MediaMetadata string
}

// collectAttachments returns the rows in the unified
// `attachments` collection that point at memo. One row
// per file: the collection's single-file `blob` field
// is the only file each row carries, so a single query
// is enough.
func (s *UserServer) collectAttachments(memo *core.Record) ([]attachmentRef, error) {
	memoID := memo.Id
	rows, err := s.app.FindRecordsByFilter(
		"attachments", "memo={:m}", "", 0, 0, map[string]any{"m": memoID},
	)
	if err != nil {
		return nil, err
	}
	out := make([]attachmentRef, 0, len(rows))
	for _, r := range rows {
		filename := r.GetString("filename")
		if filename == "" {
			continue
		}
		mime := guessMimeFromFilename(filename)
		out = append(out, attachmentRef{
			UID:           r.Id,
			Filename:      filename,
			MimeType:      mime,
			File:          r,
			Collection:    "attachments",
			MediaMetadata: r.GetString("media_metadata"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out, nil
}

// attachmentFilenames returns the file name attached to
// a row in the unified `attachments` collection (one
// file per row, on the `filename` column).
func attachmentFilenames(rec *core.Record) []string {
	if f := rec.GetString("filename"); f != "" {
		return []string{f}
	}
	return nil
}

// writeAttachmentToArchive writes the attachment's file
// bytes to `attachments/<uid>/<safe-filename>` and
// returns the export record entry.
func (s *UserServer) writeAttachmentToArchive(w *zip.Writer, a attachmentRef, exportTime time.Time) (exportAttachment, error) {
	entry := exportAttachment{
		UID:        a.UID,
		Filename:   a.Filename,
		Type:       a.MimeType,
		CreateTime: rfc3339UTC(a.File.GetDateTime("created").Time()),
	}
	safeName := safeFilename(a.Filename)
	entry.Path = fmt.Sprintf("attachments/%s/%s", a.UID, safeName)

	fs, err := s.app.NewFilesystem()
	if err != nil {
		return entry, fmt.Errorf("new filesystem: %w", err)
	}
	coll, err := s.app.FindCollectionByNameOrId(a.Collection)
	if err != nil {
		return entry, fmt.Errorf("find collection: %w", err)
	}
	fileKey := dirForFilenames(coll.Id, a.File.Id, a.Filename)
	rc, err := fs.GetFile(fileKey)
	if err != nil {
		return entry, nil
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return entry, fmt.Errorf("read file: %w", err)
	}
	sum := sha256.Sum256(data)
	entry.SHA256 = hex.EncodeToString(sum[:])
	entry.Size = int64(len(data))

	if a.MediaMetadata != "" {
		var raw map[string]any
		if err := json.Unmarshal([]byte(a.MediaMetadata), &raw); err == nil {
			entry.MediaMeta = mediaMetaFromJSON(raw)
		}
	}

	header := &zip.FileHeader{
		Name:     entry.Path,
		Method:   zip.Deflate,
		Modified: exportTime,
	}
	writer, err := w.CreateHeader(header)
	if err != nil {
		return entry, fmt.Errorf("create attachment entry: %w", err)
	}
	if _, err := writer.Write(data); err != nil {
		return entry, fmt.Errorf("write attachment bytes: %w", err)
	}
	return entry, nil
}

// readLocation reads the optional `location` field out of
// the `payload` JSON column.
func readLocation(rec *core.Record) *exportLocation {
	raw := rec.GetString("payload")
	if raw == "" {
		return nil
	}
	var payload struct {
		Location exportLocation `json:"location"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return nil
	}
	if payload.Location.Placeholder == "" && payload.Location.Latitude == 0 && payload.Location.Longitude == 0 {
		return nil
	}
	return &payload.Location
}

// memoVisibilityToString maps the PocketBase stored
// value to the public API's Visibility enum string.
func memoVisibilityToString(in string) string {
	switch in {
	case "PRIVATE", "PROTECTED", "PUBLIC", "SPACE":
		return in
	default:
		return "PRIVATE"
	}
}

// memoParentUID returns the UID of the memo this one
// comments on, if any.
func memoParentUID(app core.App, memo *core.Record) (string, bool) {
	rels, err := app.FindRecordsByFilter(
		"memo_relations", "memo={:m} && type='COMMENT'", "", 1, 0,
		map[string]any{"m": memo.Id},
	)
	if err != nil || len(rels) == 0 {
		return "", false
	}
	parent, err := app.FindRecordById("memos", rels[0].GetString("related_memo"))
	if err != nil {
		return "", false
	}
	return parent.Id, true
}

// memoReferenceUIDs returns the UIDs of every memo this
// one has a REFERENCE relation to.
func memoReferenceUIDs(app core.App, memo *core.Record) ([]string, error) {
	rels, err := app.FindRecordsByFilter(
		"memo_relations", "memo={:m} && type='REFERENCE'", "", 0, 0,
		map[string]any{"m": memo.Id},
	)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rels {
		target, err := app.FindRecordById("memos", r.GetString("related_memo"))
		if err != nil {
			continue
		}
		out = append(out, target.Id)
	}
	sort.Strings(out)
	return out, nil
}

// mediaMetaFromJSON converts the JSON encoding of the
// `media_metadata` column into the export shape.
func mediaMetaFromJSON(raw map[string]any) *exportMediaMeta {
	out := &exportMediaMeta{}
	if w, ok := raw["width"].(float64); ok {
		v := int32(w)
		out.Width = &v
	}
	if h, ok := raw["height"].(float64); ok {
		v := int32(h)
		out.Height = &v
	}
	if d, ok := raw["duration_us"].(float64); ok {
		v := int64(d)
		out.DurationUs = &v
	}
	if out.Width == nil && out.Height == nil && out.DurationUs == nil {
		return nil
	}
	return out
}

// guessMimeFromFilename returns a best-effort MIME type
// from the filename extension.
func guessMimeFromFilename(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".wav"):
		return "audio/wav"
	case strings.HasSuffix(n, ".mp3"):
		return "audio/mpeg"
	case strings.HasSuffix(n, ".ogg"):
		return "audio/ogg"
	case strings.HasSuffix(n, ".flac"):
		return "audio/flac"
	case strings.HasSuffix(n, ".zip"):
		return "application/zip"
	case strings.HasSuffix(n, ".png"):
		return "image/png"
	case strings.HasSuffix(n, ".jpg"), strings.HasSuffix(n, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(n, ".gif"):
		return "image/gif"
	case strings.HasSuffix(n, ".webp"):
		return "image/webp"
	case strings.HasSuffix(n, ".pdf"):
		return "application/pdf"
	default:
		return "application/octet-stream"
	}
}

// # THE ARCHIVE CEILING
//
// The export builds a ZIP in memory and returns it as a single
// `google.api.HttpBody`, so its peak allocation is the archive's whole
// size (plus the copy the response makes). Without a ceiling that is an
// unbounded allocation an ordinary user can trigger with their own
// attachments — no privilege, no malformed input, just a large account.

// It is deliberately SMALLER than the import ceiling, and the two are
// not interchangeable:
//
//   - an IMPORT streams its chunks to a staging FILE on disk, so a
//     256 MiB archive costs disk, not memory;
//   - an EXPORT builds the whole ZIP in RAM and returns it as one
//     `HttpBody`, so its ceiling is a MEMORY ceiling.
//
// Tying the export to the import cap (as an earlier comment claimed)
// would have made this bound useless on the machine it was written for:
// 256 MiB of in-memory archive is the entire 256 MB cgroup, so a single
// export could still OOM the process. 64 MiB leaves room for the
// archive, the response copy, and the rest of the process.
//
// The trade is deliberate: an account whose export exceeds this cannot
// round-trip in one call. That is the honest limit of an in-memory
// export on a small machine; the design doc's own answer is to STREAM
// the export, which is the fix if a real install needs more.
const exportMaxArchiveBytes int64 = 64 * 1024 * 1024

// errExportTooLarge reports that the archive reached the ceiling.
var errExportTooLarge = stderrors.New("export archive exceeds the size ceiling")

// cappedWriter refuses to write past a byte ceiling.
//
// It is wrapped around the ZIP writer's output rather than checked after
// the archive is complete, because a check afterwards would mean the
// allocation had ALREADY happened — which is the thing being prevented.
// The write that would cross the ceiling fails instead of being
// truncated, so the caller can abandon the export cleanly rather than
// emit a corrupt archive.
type cappedWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.written+int64(len(p)) > c.limit {
		return 0, errExportTooLarge
	}
	n, err := c.w.Write(p)
	c.written += int64(n)
	return n, err
}
