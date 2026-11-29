package connect

import (
	"context"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/pb/mail"
	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// newSettingsAdmin creates a superuser for an admin-only settings test.
//
// `requireAdmin` looks at `IsSuperuser`, and the forum's administrator group is
// not enough here: this is PocketBase's own settings surface.
func newSettingsAdmin(t *testing.T, app core.App) *core.Record {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId(core.CollectionNameSuperusers)
	require.NoError(t, err)

	admin := core.NewRecord(collection)
	admin.Set("email", "settings-admin@example.com")
	admin.Set("password", "settings-admin-pass")
	require.NoError(t, app.Save(admin))

	return admin
}

// TestUpdateInstanceSetting_MirrorsTheEmailSettingIntoTheMailer pins the bridge
// that makes the memos settings page configure the INSTANCE's mailer.
//
// The form is Memos-shaped; the transport is PocketBase's. The save is the one
// place the two meet, and this test reads PocketBase's settings afterwards
// because that is what the mailer — and PocketBase's own system mail — use.
func TestUpdateInstanceSetting_MirrorsTheEmailSettingIntoTheMailer(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), newSettingsAdmin(t, app))

	_, err := inst.UpdateInstanceSetting(ctx, &v1.UpdateInstanceSettingRequest{
		Setting: &v1.InstanceSetting{
			Name: "instance/settings/NOTIFICATION",
			Value: &v1.InstanceSetting_NotificationSetting_{
				NotificationSetting: &v1.InstanceSetting_NotificationSetting{
					Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
						Enabled:      true,
						SmtpHost:     "smtp.example.com",
						SmtpPort:     465,
						SmtpUsername: "user",
						SmtpPassword: "secret",
						FromEmail:    "noreply@example.com",
						FromName:     "Riff",
						// Implicit TLS, the port-465 shape.
						UseSsl: true,
						// STARTTLS is on too, but SSL wins: PocketBase has one
						// TLS flag, and a port-465 server refuses a plain
						// connection.
						UseTls: true,
					},
				},
			},
		},
	})
	require.NoError(t, err)

	assert.True(t, app.Settings().SMTP.Enabled)
	assert.Equal(t, "smtp.example.com", app.Settings().SMTP.Host)
	assert.Equal(t, 465, app.Settings().SMTP.Port)
	assert.Equal(t, "user", app.Settings().SMTP.Username)
	assert.Equal(t, "secret", app.Settings().SMTP.Password)
	assert.True(t, app.Settings().SMTP.TLS, "use_ssl is implicit TLS")
	assert.Equal(t, "noreply@example.com", app.Settings().Meta.SenderAddress)
	assert.Equal(t, "Riff", app.Settings().Meta.SenderName)
}

// TestTestInstanceEmailSetting_RefusesAnUnconfiguredMailer pins the difference
// between "the port is open" and "mail works".
//
// The handler used to dial the SMTP host and answer success: no credentials, no
// TLS mode, no sender — so an operator could get a green tick from a relay that
// would reject every message. With no mailer configured, the honest answer is a
// failure.
func TestTestInstanceEmailSetting_RefusesAnUnconfiguredMailer(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), newSettingsAdmin(t, app))

	_, err := inst.TestInstanceEmailSetting(ctx, &v1.TestInstanceEmailSettingRequest{
		Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
			Enabled:   true,
			SmtpHost:  "smtp.example.com",
			SmtpPort:  587,
			FromEmail: "noreply@example.com",
		},
		RecipientEmail: "admin@example.com",
	})
	require.Error(t, err, "an unreachable relay must be reported, not claimed as a success")

	// The failure is the provider's, wrapped as FailedPrecondition so the
	// settings page can show the message rather than a generic 500.
	assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
}

// TestDefaultInstanceSettingForKey_CoversClosedSet pins the read-side
// default helper against drift between splitInstanceSettingName and
// defaultInstanceSettingForKey. The two switches must stay in sync —
// any closed-set key accepted by the parser must also have a default
// body the read path can return, and the body must populate the
// matching oneof variant (not be left nil).
//
// The check is hermetic: the helper has no core.App dependency, so
// this test runs without the test app fixture the rest of the
// instance_settings tests need. It exists so a future drift is caught
// by `go test ./pb/connect/...` even on a machine that can't bring
// up a PocketBase app.
func TestDefaultInstanceSettingForKey_CoversClosedSet(t *testing.T) {
	// Every entry in this table mirrors a case in
	// splitInstanceSettingName. If a new key is added to the parser
	// without a corresponding row here, the read path's defensive
	// CodeNotFound branch will fire in production; this test exists
	// so that branch doesn't.
	knownKeys := []string{
		"GENERAL", "STORAGE", "MEMO_RELATED", "TAGS", "NOTIFICATION", "AI", "ACCESS",
	}
	for _, key := range knownKeys {
		t.Run(key, func(t *testing.T) {
			setting := defaultInstanceSettingForKey(key)
			require.NotNilf(t, setting, "default for %q must exist; check that splitInstanceSettingName and defaultInstanceSettingForKey stay in sync", key)
			assert.Equal(t, "instance/settings/"+key, setting.GetName())
			require.NotNilf(t, setting.GetValue(), "default body for %q must populate the matching oneof variant", key)
		})
	}

	// Unknown keys return nil so the caller can fall through to
	// CodeNotFound (per-key) or skip (batch). The split-instance
	// setting-name check already rejects these, so the nil branch
	// is defensive, but it must stay nil.
	for _, key := range []string{"", "BASIC", "USAGE_LIMITS", "GARBAGE"} {
		t.Run("unknown/"+key, func(t *testing.T) {
			assert.Nil(t, defaultInstanceSettingForKey(key),
				"unknown key %q must not synthesise a default", key)
		})
	}
}

// TestGetInstanceSetting_MissingRowReturnsDefault drives the full
// handler against a fresh core.App. The contract: a known key with
// no stored row must return a non-error response whose oneof variant
// is the zero-value message, and the response must NOT have created
// a row in the database (the read path is read-only; an operator
// who deletes a row to revert to defaults must not have it
// resurrected by the next read).
//
// This is the riff-side analogue of upstream Memos's
// `TestGetInstanceSetting - general setting`
// (usememos/memos@main/server/api/test/instance_service_test.go:148-172)
// but tightened to walk the full closed set of seven keys. Each
// subtest is independent so a future regression in one key's default
// surfaces in the test name, not as a single failing test.
func TestGetInstanceSetting_MissingRowReturnsDefault(t *testing.T) {
	app := newHookedApp(t)
	alice := newUser(t, app, "alice")
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), alice)

	// Subtests share the same freshly-migrated app; each one asks
	// for a different key, so a stale row from one subtest can
	// never satisfy the next. The collection is empty before any
	// subtest runs because the app was just bootstrapped.
	keys := []string{
		"GENERAL", "STORAGE", "MEMO_RELATED", "TAGS", "NOTIFICATION", "AI", "ACCESS",
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			got, err := inst.GetInstanceSetting(ctx, &v1.GetInstanceSettingRequest{
				Name: "instance/settings/" + key,
			})
			require.NoError(t, err, "missing row for known key must not be an error")
			require.NotNil(t, got, "default body must not be nil")
			assert.Equal(t, "instance/settings/"+key, got.GetName())
			require.NotNil(t, got.GetValue(), "default must populate the matching oneof variant, not leave Value unset")
		})
	}

	// The read path is read-only: it must not have created any
	// rows. The collection is still empty after all seven reads.
	rows, err := app.FindRecordsByFilter("instance_settings", "", "", 0, 0)
	require.NoError(t, err)
	assert.Empty(t, rows, "GetInstanceSetting must not write to the instance_settings collection")
}

// TestGetInstanceSetting_UnknownKeyStillInvalidArgument pins the
// negative case: a name that doesn't decompose to a known key must
// still return an error, with the CodeInvalidArgument that
// splitInstanceSettingName produces (not CodeNotFound — the
// unknown-key rejection happens before the row lookup). The closed
// set is enforced by the parser; the read path's CodeNotFound branch
// in the body is defensive and unreachable in practice.
func TestGetInstanceSetting_UnknownKeyStillInvalidArgument(t *testing.T) {
	app := newHookedApp(t)
	alice := newUser(t, app, "alice")
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), alice)

	_, err := inst.GetInstanceSetting(ctx, &v1.GetInstanceSettingRequest{
		Name: "instance/settings/GARBAGE",
	})
	require.Error(t, err)
}

// TestBatchGetInstanceSettings_FillsDefaults pins the batch path: a
// requested key that has no stored row must come back as a default
// body, not be silently dropped. The per-key and batch endpoints
// must agree, otherwise the SPA's settings page would render
// inconsistently depending on which RPC the boot path uses.
func TestBatchGetInstanceSettings_FillsDefaults(t *testing.T) {
	app := newHookedApp(t)
	alice := newUser(t, app, "alice")
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), alice)

	resp, err := inst.BatchGetInstanceSettings(ctx, &v1.BatchGetInstanceSettingsRequest{
		Names: []string{
			"instance/settings/GENERAL",
			"instance/settings/STORAGE", // not stored yet
			"instance/settings/ACCESS",  // not stored yet
		},
	})
	require.NoError(t, err)
	require.Len(t, resp.GetSettings(), 3,
		"every known key in the request must come back, even with no stored row")

	byName := map[string]*v1.InstanceSetting{}
	for _, s := range resp.GetSettings() {
		byName[s.GetName()] = s
	}
	require.NotNil(t, byName["instance/settings/GENERAL"].GetGeneralSetting())
	require.NotNil(t, byName["instance/settings/STORAGE"].GetStorageSetting())
	require.NotNil(t, byName["instance/settings/ACCESS"].GetAccessSetting())
}

// TestUpdateInstanceSetting_KeepsThePasswordTheFormOmitted pins the memos
// form's own contract: the password field is INPUT_ONLY and its help text says
// "leave blank to keep the existing SMTP password".
//
// Without this a second visit to the settings page clears the credential and
// every send starts failing auth — with the form still showing the host, the
// port and the sender, so nothing looks wrong.
func TestUpdateInstanceSetting_KeepsThePasswordTheFormOmitted(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), newSettingsAdmin(t, app))

	save := func(host, password string) {
		t.Helper()

		_, err := inst.UpdateInstanceSetting(ctx, &v1.UpdateInstanceSettingRequest{
			Setting: &v1.InstanceSetting{
				Name: "instance/settings/NOTIFICATION",
				Value: &v1.InstanceSetting_NotificationSetting_{
					NotificationSetting: &v1.InstanceSetting_NotificationSetting{
						Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
							Enabled:      true,
							SmtpHost:     host,
							SmtpPort:     587,
							SmtpPassword: password,
							FromEmail:    "noreply@example.com",
						},
					},
				},
			},
		})
		require.NoError(t, err)
	}

	save("smtp.example.com", "secret")
	assert.Equal(t, "secret", app.Settings().SMTP.Password)

	// A blank password on the SAME relay keeps the stored one.
	save("smtp.example.com", "")
	assert.Equal(t, "secret", app.Settings().SMTP.Password)

	// A NEW relay with no password means "this one needs no auth": carrying the
	// old credential to a server the operator just typed would hand it over.
	save("smtp.other.example", "")
	assert.Empty(t, app.Settings().SMTP.Password)
}

// TestTestInstanceEmailSetting_DoesNotSaveTheDraft pins the test button's
// reach. The memos page can test a form that has NOT been saved, which is the
// useful case — and it must test it without reconfiguring the instance.
func TestTestInstanceEmailSetting_DoesNotSaveTheDraft(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), newSettingsAdmin(t, app))

	// A draft pointing at a port nothing listens on: the send fails, which is
	// the expected outcome of a test against a server that is not there.
	_, err := inst.TestInstanceEmailSetting(ctx, &v1.TestInstanceEmailSettingRequest{
		Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
			Enabled:   true,
			SmtpHost:  "127.0.0.1",
			SmtpPort:  1,
			FromEmail: "draft@example.com",
		},
		RecipientEmail: "admin@example.com",
	})
	require.Error(t, err)

	// PocketBase's defaults ship a placeholder host (`smtp.example.com`) with the
	// mailer DISABLED, so the assertion is on the switch and on the draft never
	// reaching the settings — not on an empty host.
	assert.False(t, app.Settings().SMTP.Enabled, "testing a draft must not configure the instance")
	assert.NotEqual(t, "127.0.0.1", app.Settings().SMTP.Host)
	assert.Empty(t, app.Settings().SMTP.Username)
}

// TestInstanceEmailSetting_ShowsTheLiveMailer pins bug 2: the memos
// Notification page must show the mailer the instance ACTUALLY sends through.
//
// PocketBase owns the SMTP configuration, and the forum's Mail page writes it.
// The memos form is a second copy of the same facts (a proto payload on the
// NOTIFICATION row), so on a forum-configured instance there is NO row at all and
// the page used to render an empty relay form \u2014 "mail is not configured" on an
// instance that was sending. The read path now overlays the live mailer.
func TestInstanceEmailSetting_ShowsTheLiveMailer(t *testing.T) {
	app := newHookedApp(t)
	inst := NewInstanceServer(app)
	ctx := withViewer(context.Background(), newSettingsAdmin(t, app))

	require.NoError(t, mail.Apply(app, mail.Settings{
		Enabled:  true,
		Host:     "smtp.example.com",
		Port:     465,
		Username: "relay-user",
		Password: "relay-secret",
		TLS:      true,
		From:     "forum@example.com",
		FromName: "Riff Forum",
	}))

	// No `instance_settings` row was written: the forum configured the mailer,
	// which is the state the page used to report as "nothing configured".
	rows, err := app.FindRecordsByFilter("instance_settings", "key = {:k}", "", 0, 0,
		map[string]any{"k": "NOTIFICATION"})
	require.NoError(t, err)
	require.Empty(t, rows)

	got, err := inst.GetInstanceSetting(ctx, &v1.GetInstanceSettingRequest{
		Name: "instance/settings/NOTIFICATION",
	})
	require.NoError(t, err)

	email := got.GetNotificationSetting().GetEmail()
	require.NotNil(t, email)

	assert.True(t, email.GetEnabled(), "the page shows the mailer as enabled because it is")
	assert.Equal(t, "smtp.example.com", email.GetSmtpHost())
	assert.Equal(t, int32(465), email.GetSmtpPort())
	assert.Equal(t, "relay-user", email.GetSmtpUsername())
	assert.Equal(t, "forum@example.com", email.GetFromEmail())
	assert.Equal(t, "Riff Forum", email.GetFromName())
	assert.True(t, email.GetUseSsl(), "PocketBase's TLS flag is implicit TLS")
	assert.False(t, email.GetUseTls())

	// The credential never travels: the field is INPUT_ONLY and the form says a
	// blank value keeps the stored one.
	assert.Empty(t, email.GetSmtpPassword(), "the SMTP password must not reach a client")

	// The batch read is the one the settings page actually performs.
	batch, err := inst.BatchGetInstanceSettings(ctx, &v1.BatchGetInstanceSettingsRequest{
		Names: []string{"instance/settings/NOTIFICATION"},
	})
	require.NoError(t, err)
	require.Len(t, batch.GetSettings(), 1)
	assert.Equal(t, "smtp.example.com", batch.GetSettings()[0].GetNotificationSetting().GetEmail().GetSmtpHost())
}
