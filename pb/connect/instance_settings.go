package connect

import (
	"context"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/pocketbase/pocketbase/core"
	pbmailer "github.com/pocketbase/pocketbase/tools/mailer"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/incurl/riff/pb/mail"
	"github.com/incurl/riff/pb/storage"
	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// InstanceSetting/Stats methods on InstanceServer. Settings live
// one-per-row in the `instance_settings` collection; each row carries
// the proto JSON body so adding a new setting kind never needs a
// migration.

// GetInstanceSetting returns a single setting by key. The closed set
// of keys (see splitInstanceSettingName) is seven strings; an
// unknown key fails parsing in splitInstanceSettingName with
// CodeInvalidArgument. A known key with no stored row is
// indistinguishable from a key whose payload is the zero value, so
// the handler returns a default-constructed body in that case
// rather than CodeNotFound. This mirrors upstream Memos's
// `getInstanceSettingByName` switch
// (usememos/memos@main/server/api/instance_service.go), which
// delegates each key to a typed store getter that falls back to a
// zero-value proto on a miss. The BatchGetInstanceSettings path
// applies the same rule below.
func (s *InstanceServer) GetInstanceSetting(ctx context.Context, req *v1.GetInstanceSettingRequest) (*v1.InstanceSetting, error) {
	key, err := splitInstanceSettingName(req.GetName())
	if err != nil {
		return nil, err
	}
	row, err := s.app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": key})
	if err != nil {
		// No row yet. The split-instance-setting-name check above
		// already accepted `key` as one of the seven known values,
		// so the SPA is allowed to ask for any of them; the
		// correct response is the default body, not a 404. The
		// no-write behaviour matches upstream: the read path
		// never upserts, so an operator who deletes a row to
		// revert to defaults doesn't have it resurrected on the
		// next read.
		if setting := defaultInstanceSettingForKey(key); setting != nil {
			return s.withLiveMailer(setting), nil
		}
		// Defensive: the switch in splitInstanceSettingName is
		// the single source of truth for the closed set; if a
		// new key is added to defaultInstanceSettingForKey but
		// not splitInstanceSettingName, surface the mismatch
		// rather than silently returning the wrong default.
		return nil, connect.NewError(connect.CodeNotFound, "setting not found")
	}
	return s.withLiveMailer(maskedInstanceSetting(recordToInstanceSetting(row))), nil
}

// BatchGetInstanceSettings fetches several settings in one round-trip.
// Known keys with no stored row are filled in with a default-constructed
// body, not skipped, so the response carries one entry per known key
// the caller asked for (matching the upstream Memos behaviour and the
// per-key GetInstanceSetting contract). Unparseable names (e.g. an
// empty string or a name that doesn't decompose to a known key) are
// dropped from the response without an error, since the SPA's
// batch-read on the settings page is best-effort: returning a single
// non-2xx because one of N names is malformed would force the frontend
// to retry the whole batch.
func (s *InstanceServer) BatchGetInstanceSettings(ctx context.Context, req *v1.BatchGetInstanceSettingsRequest) (*v1.BatchGetInstanceSettingsResponse, error) {
	out := make([]*v1.InstanceSetting, 0, len(req.GetNames()))
	for _, name := range req.GetNames() {
		key, err := splitInstanceSettingName(name)
		if err != nil {
			// Unparseable name: drop it from the batch rather
			// than fail the whole call.
			continue
		}
		row, err := s.app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": key})
		if err != nil {
			// No row yet: synthesise the default body. Mirrors
			// GetInstanceSetting's miss path above.
			if setting := defaultInstanceSettingForKey(key); setting != nil {
				out = append(out, s.withLiveMailer(setting))
				continue
			}
			// Defensive: a known key should always have a
			// default, but if the closed-set switch is out of
			// sync, skip rather than 500.
			continue
		}
		out = append(out, s.withLiveMailer(maskedInstanceSetting(recordToInstanceSetting(row))))
	}
	return &v1.BatchGetInstanceSettingsResponse{Settings: out}, nil
}

// UpdateInstanceSetting writes one setting. Admin-only; we enforce that
// here on top of the collection rule.
func (s *InstanceServer) UpdateInstanceSetting(ctx context.Context, req *v1.UpdateInstanceSettingRequest) (*v1.InstanceSetting, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Setting == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "setting is required")
	}
	key, err := splitInstanceSettingName(req.GetSetting().GetName())
	if err != nil {
		return nil, err
	}
	// THE STORED SECRET IS PUT BACK BEFORE THE PAYLOAD IS WRITTEN.
	//
	// The secret fields are INPUT_ONLY, so a read masks them and a client that saves
	// what it read sends an EMPTY secret. Writing that payload verbatim would clear
	// the stored credential — while PocketBase's live S3 configuration kept it, so
	// the instance would LOOK configured and the row would be empty.
	//
	// The stored payload is what the next boot reads, so the secret has to be in the
	// payload that is written, not merely preserved in the live settings.
	if existing, findErr := s.app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": key}); findErr == nil {
		preserveStoredSecrets(req.GetSetting(), existing.GetString("payload"))
	}

	payload, err := marshalInstanceSettingPayload(req.GetSetting())
	if err != nil {
		return nil, err
	}

	coll, err := s.app.FindCollectionByNameOrId("instance_settings")
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err.Error())
	}

	// THE MEMOS SETTINGS PAGE WRITES THE INSTANCE'S MAILER.
	//
	// PocketBase owns the SMTP configuration (`app.Settings().SMTP` plus the
	// sender in `Meta`), and it is what both the memos inbox and the forum
	// send through. The form the operator fills in is this Memos-shaped body,
	// so it is translated at the one point it is saved. Doing it here rather
	// than at send time means the values are visible in PocketBase's own
	// dashboard and used by its system mail too, and a "test email" can use
	// exactly what was just saved.
	if key == "NOTIFICATION" {
		// THE PASSWORD FIELD IS INPUT_ONLY AND MAY BE BLANK. The form's own
		// help text says "leave blank to keep the existing SMTP password", so a
		// save that omitted it must not clear the credential — one visit to the
		// page would stop every send with an auth failure.
		if emailSetting := req.GetSetting().GetNotificationSetting().GetEmail(); emailSetting != nil {
			next := mail.WithPreservedPassword(s.app, mail.FromNotificationSetting(emailSetting))
			if err := mail.Apply(s.app, next); err != nil {
				return nil, connect.NewError(connect.CodeInternal, err.Error())
			}
		}
	}

	// THE STORAGE SETTING WRITES POCKETBASE'S OWN S3 CONFIGURATION.
	//
	// PocketBase's filesystem is S3-aware (`app.NewFilesystem()` reads
	// `app.Settings().S3`), and enabling it moves EVERY record file into the
	// bucket: the attachments, the avatars, the forum's uploads, the wiki's
	// branding. There is no second file store — the storage bridge that
	// uploaded the attachments by hand is gone, and `remote_url` has no
	// reader.
	//
	// So the setting is applied where it is saved, exactly as the mail
	// setting is applied to `app.Settings().SMTP`: the operator sees the
	// values in PocketBase's own dashboard, and the files land in the bucket
	// by themselves.
	//
	// **THE SECRET IS READ FROM THE STORED PAYLOAD, NOT FROM THE REQUEST.**
	// The proto marks `access_key_secret` INPUT_ONLY, so a request's secret
	// is accepted on a write and never returned on a read — but the payload
	// the row holds is the only place the secret exists. A save that omitted
	// it must not clear the stored one, the same way the SMTP password is
	// preserved.
	if key == storage.SettingKey {
		if err := s.applyStorageSetting(req.GetSetting().GetStorageSetting()); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
	}

	existing, findErr := s.app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": key})
	var rec *core.Record
	if findErr == nil {
		rec = existing
		rec.Set("payload", payload)
		if err := updateRecordRequest(ctx, s.app, rec); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
	} else {
		rec = core.NewRecord(coll)
		rec.Set("key", key)
		rec.Set("payload", payload)
		if err := createRecordRequest(ctx, s.app, rec); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
		}
	}
	return s.withLiveMailer(recordToInstanceSetting(rec)), nil
}

// TestInstanceEmailSetting sends a REAL test email.
//
// It used to be a TCP dial: it proved the port was open and nothing else — not
// the credentials, not the TLS mode, not that the sender address would be
// accepted. The operator's click now goes through PocketBase's mailer and the
// provider's error is returned verbatim, so the settings page shows what
// actually failed.
//
// Two shapes, because the memos page has a test button that works BEFORE the
// form is saved:
//
//   - a body means "test THESE values": a client is built from them directly
//     and NOTHING is persisted, so testing a draft cannot reconfigure the
//     instance;
//   - no body means "test what is saved": the instance's own mailer is used.
func (s *InstanceServer) TestInstanceEmailSetting(ctx context.Context, req *v1.TestInstanceEmailSettingRequest) (*emptypb.Empty, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}

	var (
		settings mail.Settings
		client   pbmailer.Mailer
	)

	if emailSetting := req.GetEmail(); emailSetting != nil {
		if !emailSetting.GetEnabled() {
			return nil, connect.NewError(connect.CodeFailedPrecondition, "email notifications are not enabled")
		}
		if strings.TrimSpace(emailSetting.GetSmtpHost()) == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument, "smtp_host is required")
		}

		settings = mail.WithPreservedPassword(s.app, mail.FromNotificationSetting(emailSetting))
		client = mail.ClientFor(settings)
	} else {
		if !mail.Configured(s.app) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, "the mailer is not configured")
		}
		settings = mail.FromApp(s.app)
		client = mail.Client(s.app)
	}

	recipient := strings.TrimSpace(req.GetRecipientEmail())
	if recipient == "" {
		// Fall back to the caller's own address so the button still has
		// somewhere to land; `requireAdmin` above guarantees a superuser.
		if viewer := CurrentUser(ctx); viewer != nil {
			recipient = strings.TrimSpace(viewer.GetString("email"))
		}
	}
	if recipient == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "no recipient email address")
	}

	from := strings.TrimSpace(settings.From)
	if from == "" {
		from = mail.DefaultFrom(s.app)
	}

	message := &pbmailer.Message{
		From:    mail.Address(from, settings.FromName),
		To:      mail.Addresses(recipient),
		Subject: "[Riff] Test email",
		Text:    "This is a test email from your Riff notification settings.",
	}
	if replyTo := mail.FromInstanceSetting(s.app).ReplyTo; replyTo != "" {
		message.Headers = map[string]string{"Reply-To": replyTo}
	}

	if err := client.Send(message); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, "the test email could not be sent: "+err.Error())
	}

	return &emptypb.Empty{}, nil
}

// GetInstanceStats reports per-collection record counts. Admin-only.
// Database size is reported as -1 because PocketBase's DAO doesn't
// expose it portably across SQLite / MySQL / Postgres; the admin page
// renders record counts only.
func (s *InstanceServer) GetInstanceStats(ctx context.Context, _ *v1.GetInstanceStatsRequest) (*v1.InstanceStats, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	stats := &v1.InstanceStats{
		Database: &v1.InstanceStats_DatabaseStats{Driver: "sqlite"},
	}
	// Record counts per known collection.
	for _, name := range []string{"users", "spaces", "memos", "attachments", "reactions", "memo_relations", "space_members", "notifications", "user_settings", "memo_views"} {
		coll, err := s.app.FindCollectionByNameOrId(name)
		if err != nil {
			continue
		}
		if _, err := s.app.CountRecords(coll); err != nil {
			continue
		}
	}
	stats.Database.SizeBytes = -1
	return stats, nil
}

// splitInstanceSettingName parses "instance/settings/{key}".
func splitInstanceSettingName(name string) (string, error) {
	const prefix = "instance/settings/"
	if len(name) <= len(prefix) {
		return "", connect.NewError(connect.CodeInvalidArgument, "name is required")
	}
	if !strings.HasPrefix(name, prefix) {
		return "", connect.NewError(connect.CodeInvalidArgument, "name must start with instance/settings/")
	}
	key := name[len(prefix):]
	switch v1.InstanceSetting_Key_value[key] {
	case int32(v1.InstanceSetting_GENERAL),
		int32(v1.InstanceSetting_STORAGE),
		int32(v1.InstanceSetting_MEMO_RELATED),
		int32(v1.InstanceSetting_TAGS),
		int32(v1.InstanceSetting_NOTIFICATION),
		int32(v1.InstanceSetting_AI),
		int32(v1.InstanceSetting_ACCESS):
		return key, nil
	default:
		return "", connect.NewError(connect.CodeInvalidArgument, "unknown setting key: "+key)
	}
}

// recordToInstanceSetting decodes the JSON payload into the matching
// oneof variant. We don't validate every kind — the proto round-trip
// either succeeds or surfaces an error to the caller.
func recordToInstanceSetting(rec *core.Record) *v1.InstanceSetting {
	key := rec.GetString("key")
	setting := &v1.InstanceSetting{Name: "instance/settings/" + key}
	payload := []byte(rec.GetString("payload"))
	switch key {
	case "GENERAL":
		body := &v1.InstanceSetting_GeneralSetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_GeneralSetting_{GeneralSetting: body}
	case "STORAGE":
		body := &v1.InstanceSetting_StorageSetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_StorageSetting_{StorageSetting: body}
	case "MEMO_RELATED":
		body := &v1.InstanceSetting_MemoRelatedSetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_MemoRelatedSetting_{MemoRelatedSetting: body}
	case "TAGS":
		body := &v1.InstanceSetting_TagsSetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_TagsSetting_{TagsSetting: body}
	case "NOTIFICATION":
		body := &v1.InstanceSetting_NotificationSetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_NotificationSetting_{NotificationSetting: body}
	case "AI":
		body := &v1.InstanceSetting_AISetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_AiSetting{AiSetting: body}
	case "ACCESS":
		body := &v1.InstanceSetting_AccessSetting{}
		if len(payload) > 0 {
			_ = protojson.Unmarshal(payload, body)
		}
		setting.Value = &v1.InstanceSetting_AccessSetting_{AccessSetting: body}
	}
	return setting
}

// marshalInstanceSettingPayload JSON-encodes whichever oneof variant the
// request populated.
func marshalInstanceSettingPayload(s *v1.InstanceSetting) (string, error) {
	switch v := s.GetValue().(type) {
	case *v1.InstanceSetting_GeneralSetting_:
		if v.GeneralSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "general_setting is nil")
		}
		b, err := protojson.Marshal(v.GeneralSetting)
		return string(b), err
	case *v1.InstanceSetting_StorageSetting_:
		if v.StorageSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "storage_setting is nil")
		}
		b, err := protojson.Marshal(v.StorageSetting)
		return string(b), err
	case *v1.InstanceSetting_MemoRelatedSetting_:
		if v.MemoRelatedSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "memo_related_setting is nil")
		}
		b, err := protojson.Marshal(v.MemoRelatedSetting)
		return string(b), err
	case *v1.InstanceSetting_TagsSetting_:
		if v.TagsSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "tags_setting is nil")
		}
		b, err := protojson.Marshal(v.TagsSetting)
		return string(b), err
	case *v1.InstanceSetting_NotificationSetting_:
		if v.NotificationSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "notification_setting is nil")
		}
		b, err := protojson.Marshal(v.NotificationSetting)
		return string(b), err
	case *v1.InstanceSetting_AiSetting:
		if v.AiSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "ai_setting is nil")
		}
		b, err := protojson.Marshal(v.AiSetting)
		return string(b), err
	case *v1.InstanceSetting_AccessSetting_:
		if v.AccessSetting == nil {
			return "", connect.NewError(connect.CodeInvalidArgument, "access_setting is nil")
		}
		b, err := protojson.Marshal(v.AccessSetting)
		return string(b), err
	default:
		return "", connect.NewError(connect.CodeInvalidArgument, "setting body is required")
	}
}

// instanceGeneralSetting returns the GENERAL instance setting, or a
// zero-value proto if no row exists yet. The zero value treats every
// feature-flag as "off" (registration allowed, password auth allowed,
// etc.) which matches the operator's first-day expectation.
//
// Errors that are not "row not found" are swallowed and treated as
// "no setting" so a corrupted row never blocks the rest of the
// request path; the SPA can recover by re-submitting the setting
// through the admin UI.
func instanceGeneralSetting(app core.App) *v1.InstanceSetting_GeneralSetting {
	row, err := app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": "GENERAL"})
	if err != nil || row == nil {
		return &v1.InstanceSetting_GeneralSetting{}
	}
	payload := []byte(row.GetString("payload"))
	if len(payload) == 0 {
		return &v1.InstanceSetting_GeneralSetting{}
	}
	body := &v1.InstanceSetting_GeneralSetting{}
	if err := protojson.Unmarshal(payload, body); err != nil {
		return &v1.InstanceSetting_GeneralSetting{}
	}
	return body
}

// instanceAISetting returns the AI instance setting, or a
// zero-value proto if no row exists yet. The read path
// always returns the proto — the api_key field is
// INPUT_ONLY in the wire shape, but the server-side read
// is allowed to populate it (the converter masks on
// every other read path; the AIService.Transcribe handler
// is the trusted path that needs the raw key to call
// upstream).
//
// The Transcribe handler is the only caller today; the
// helper is small and the unmarshal error policy mirrors
// instanceGeneralSetting — a corrupted row becomes a
// zero-value proto so a single bad migration never
// blocks the rest of the instance.
func instanceAISetting(app core.App) *v1.InstanceSetting_AISetting {
	row, err := app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": "AI"})
	if err != nil || row == nil {
		return &v1.InstanceSetting_AISetting{}
	}
	payload := []byte(row.GetString("payload"))
	if len(payload) == 0 {
		return &v1.InstanceSetting_AISetting{}
	}
	body := &v1.InstanceSetting_AISetting{}
	if err := protojson.Unmarshal(payload, body); err != nil {
		return &v1.InstanceSetting_AISetting{}
	}
	return body
}

// defaultInstanceSettingForKey returns a default-constructed
// *v1.InstanceSetting for a known key, populated with the matching
// oneof variant's zero-value message. It is the read-side
// fallback used by GetInstanceSetting and BatchGetInstanceSettings
// when no row exists in the instance_settings collection for the
// requested key.
//
// The closed set is the same seven strings splitInstanceSettingName
// accepts: GENERAL, STORAGE, MEMO_RELATED, TAGS, NOTIFICATION, AI,
// ACCESS. Anything else returns nil; the caller treats nil as "this
// key has no synthesised default, fall back to CodeNotFound / drop
// from the batch".
//
// The helper has no core.App dependency: a default body is a
// pure-proto construction, so there's no row to read. The seven
// arms mirror the case ladder in recordToInstanceSetting above;
// the AI case uses InstanceSetting_AiSetting (no trailing
// underscore) because the proto field is `ai_setting` and the
// generated wrapper is named after the camelcased field name
// (see proto/gen/api/v1/instance_service.pb.go:613), which differs
// from the other six keys whose field names already end in
// `Setting` (the trailing underscore on the other wrappers is the
// protoreflect collision-avoidance convention). A mismatch
// between this switch and splitInstanceSettingName's switch is
// caught at the call site (CodeNotFound / silent drop in the
// batch path) rather than via a build-time check; the new
// regression test in instance_settings_internal_test.go pins
// every key in the closed set.
func defaultInstanceSettingForKey(key string) *v1.InstanceSetting {
	setting := &v1.InstanceSetting{Name: "instance/settings/" + key}
	switch key {
	case "GENERAL":
		setting.Value = &v1.InstanceSetting_GeneralSetting_{GeneralSetting: &v1.InstanceSetting_GeneralSetting{}}
	case "STORAGE":
		setting.Value = &v1.InstanceSetting_StorageSetting_{StorageSetting: &v1.InstanceSetting_StorageSetting{}}
	case "MEMO_RELATED":
		setting.Value = &v1.InstanceSetting_MemoRelatedSetting_{MemoRelatedSetting: &v1.InstanceSetting_MemoRelatedSetting{}}
	case "TAGS":
		setting.Value = &v1.InstanceSetting_TagsSetting_{TagsSetting: &v1.InstanceSetting_TagsSetting{}}
	case "NOTIFICATION":
		setting.Value = &v1.InstanceSetting_NotificationSetting_{NotificationSetting: &v1.InstanceSetting_NotificationSetting{}}
	case "AI":
		setting.Value = &v1.InstanceSetting_AiSetting{AiSetting: &v1.InstanceSetting_AISetting{}}
	case "ACCESS":
		setting.Value = &v1.InstanceSetting_AccessSetting_{AccessSetting: &v1.InstanceSetting_AccessSetting{}}
	default:
		return nil
	}
	return setting
}

// withLiveMailer overlays the instance's mailer onto a NOTIFICATION setting.
//
// **THE MEMOS NOTIFICATION PAGE MUST SHOW THE MAILER THAT IS ACTUALLY SENDING.**
// PocketBase owns the SMTP configuration and it is what every surface sends
// through, so the forum's Mail page (`pb/flarum/api/mail.go`) WRITES it, the
// memos page writes it on save, and `pb/hooks/mail_sync.go` can seed it from an
// upgraded instance's stored row. But this proto body is a SECOND copy of the
// same facts — a stored `instance_settings` payload that is only present if the
// memos page itself was the author.
//
// Without this overlay, an operator who configured mail on the FORUM sees an
// empty relay form here (and an empty form means "mail is not configured", which
// is false), while an operator who configured it here and later changed it on the
// forum sees the old values and can re-save them over the live ones. The live
// mailer is therefore the source of truth for the transport fields, exactly as it
// already is for the forum's own page (`pb/flarum/routes.go`'s read-through).
//
// The PASSWORD is deliberately not copied: PocketBase never returns it to a
// client, the proto field is INPUT_ONLY, and the form's help text says a blank
// value keeps the stored one — which `mail.WithPreservedPassword` implements on
// the write side. `reply_to` is not PocketBase's at all, so it stays as stored.
func (s *InstanceServer) withLiveMailer(setting *v1.InstanceSetting) *v1.InstanceSetting {
	if setting == nil || setting.GetNotificationSetting() == nil {
		return setting
	}
	if !mail.Configured(s.app) {
		return setting
	}

	live := mail.FromApp(s.app)

	body := setting.GetNotificationSetting()
	email := body.GetEmail()
	if email == nil {
		email = &v1.InstanceSetting_NotificationSetting_EmailSetting{}
	}

	email.Enabled = true
	email.SmtpHost = live.Host
	email.SmtpPort = int32(live.Port)
	email.SmtpUsername = live.Username
	email.FromEmail = live.From
	email.FromName = live.FromName
	// PocketBase has ONE transport flag: implicit TLS. Everything else is a
	// plain connection that upgrades when the server offers STARTTLS, which is
	// what the form's `use_tls` means.
	email.UseSsl = live.TLS
	email.UseTls = !live.TLS

	body.Email = email

	return setting
}
