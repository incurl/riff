package mail

import (
	"encoding/json"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"

	apiv1 "github.com/incurl/riff/proto/gen/api/v1"

	_ "github.com/incurl/riff/pb/migrations"
)

// TestFromNotificationSetting_MapsTheMemosForm pins the translation between the
// form the operator fills in and the configuration PocketBase's mailer reads.
func TestFromNotificationSetting_MapsTheMemosForm(t *testing.T) {
	settings := FromNotificationSetting(&apiv1.InstanceSetting_NotificationSetting_EmailSetting{
		Enabled:      true,
		SmtpHost:     "smtp.example.com",
		SmtpPort:     465,
		SmtpUsername: "user",
		SmtpPassword: "secret",
		FromEmail:    "noreply@example.com",
		FromName:     "Riff",
		ReplyTo:      "help@example.com",
		UseSsl:       true,
	})

	assert.True(t, settings.Enabled)
	assert.Equal(t, "smtp.example.com", settings.Host)
	assert.Equal(t, 465, settings.Port)
	assert.Equal(t, "user", settings.Username)
	assert.Equal(t, "secret", settings.Password)
	// `use_ssl` is implicit TLS; `use_tls` (STARTTLS) is the plain connection
	// PocketBase upgrades when the server offers it.
	assert.True(t, settings.TLS)
	assert.Equal(t, "noreply@example.com", settings.From)
	assert.Equal(t, "Riff", settings.FromName)
	assert.Equal(t, "help@example.com", settings.ReplyTo)
}

// TestFromNotificationSetting_StartTLSIsNotImplicitTLS pins the one mapping
// that is easy to get wrong: `use_tls` must NOT select implicit TLS, because a
// server on 587 would then be dialled with TLS and refuse the connection.
func TestFromNotificationSetting_StartTLSIsNotImplicitTLS(t *testing.T) {
	settings := FromNotificationSetting(&apiv1.InstanceSetting_NotificationSetting_EmailSetting{
		Enabled:  true,
		SmtpHost: "smtp.example.com",
		UseTls:   true,
	})

	assert.False(t, settings.TLS, "use_tls is STARTTLS, which PocketBase does on a plain connection")
	assert.Equal(t, DefaultPort, settings.Port, "a missing port defaults to the submission port")
}

// TestAddress_ParsesAndFallsBack pins the sender parsing: a stored address may
// be `Name <addr>` or a bare address, and it must never fail a send.
func TestAddress_ParsesAndFallsBack(t *testing.T) {
	parsed := Address("Person <person@example.com>", "Riff")
	assert.Equal(t, "person@example.com", parsed.Address)
	assert.Equal(t, "Riff", parsed.Name, "the explicit name wins")

	fallback := Address("not an address", "Riff")
	assert.Equal(t, "not an address", fallback.Address, "a malformed address is kept verbatim")
	assert.Equal(t, "Riff", fallback.Name)

	assert.Empty(t, Addresses("", "  "))
	assert.Len(t, Addresses("a@example.com", "b@example.com"), 2)
}

// TestApply_WritesTheInstanceMailer pins the write side: PocketBase's SMTP
// block and the sender identity are what the mailer reads, so that is what a
// save must update — and the in-memory settings must reflect it immediately,
// because the next send uses them.
func TestApply_WritesTheInstanceMailer(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	require.NoError(t, Apply(app, Settings{
		Enabled:    true,
		Host:       "smtp.example.com",
		Port:       2525,
		Username:   "user",
		Password:   "secret",
		AuthMethod: "LOGIN",
		TLS:        true,
		From:       "forum@example.com",
		FromName:   "Riff Forum",
	}))

	assert.True(t, Configured(app), "an enabled host with a port is a configured mailer")
	assert.Equal(t, "smtp.example.com", app.Settings().SMTP.Host)
	assert.Equal(t, 2525, app.Settings().SMTP.Port)
	assert.Equal(t, "user", app.Settings().SMTP.Username)
	assert.Equal(t, "LOGIN", app.Settings().SMTP.AuthMethod)
	assert.True(t, app.Settings().SMTP.TLS)
	assert.Equal(t, "forum@example.com", app.Settings().Meta.SenderAddress)
	assert.Equal(t, "Riff Forum", app.Settings().Meta.SenderName)

	// An empty From keeps the sender already configured, and a zero port falls
	// back to the submission port rather than producing a client that cannot
	// dial.
	require.NoError(t, Apply(app, Settings{Enabled: true, Host: "smtp.example.com"}))
	assert.Equal(t, "forum@example.com", app.Settings().Meta.SenderAddress)
	assert.Equal(t, DefaultPort, app.Settings().SMTP.Port)
}

// TestConfigured_NeedsAHost pins the check the senders use: "enabled" alone
// would build a client with no host.
func TestConfigured_NeedsAHost(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	assert.False(t, Configured(app), "a fresh instance sends no mail")

	require.NoError(t, Apply(app, Settings{Enabled: true, Port: 587}))
	assert.False(t, Configured(app), "enabled without a host is not configured")
}

// TestFromInstanceSetting_ReadsTheStoredRow pins the upgrade path's input: the
// row this binary's predecessors wrote is what the boot sync applies.
func TestFromInstanceSetting_ReadsTheStoredRow(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	body := &apiv1.InstanceSetting_NotificationSetting{
		Email: &apiv1.InstanceSetting_NotificationSetting_EmailSetting{
			Enabled:   true,
			SmtpHost:  "smtp.example.com",
			SmtpPort:  587,
			FromEmail: "noreply@example.com",
		},
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)

	collection, err := app.FindCollectionByNameOrId("instance_settings")
	require.NoError(t, err)
	record := core.NewRecord(collection)
	record.Set("key", "NOTIFICATION")
	record.Set("payload", string(raw))
	require.NoError(t, app.Save(record))

	settings := FromInstanceSetting(app)
	assert.True(t, settings.Enabled)
	assert.Equal(t, "smtp.example.com", settings.Host)
	assert.Equal(t, 587, settings.Port)
	assert.Equal(t, "noreply@example.com", settings.From)
}

// TestSenderUsable_MatchesPocketBasesRule pins the rule the sender is judged by.
//
// The value that broke the Mail page is upstream's default `noreply@localhost`:
// syntactically an address, but PocketBase's `Meta.SenderAddress` validation
// (ozzo's `is.EmailFormat`) wants a DOTTED domain and refuses it. `SenderUsable`
// is that same validator rather than a re-derivation, so this test is the
// statement of the contract the mail form depends on.
func TestSenderUsable_MatchesPocketBasesRule(t *testing.T) {
	assert.True(t, SenderUsable("noreply@example.com"))
	assert.True(t, SenderUsable("support@example.co.uk"))
	assert.True(t, SenderUsable("  spaced@example.com  "), "the value is trimmed before it is judged")

	assert.False(t, SenderUsable("noreply@localhost"), "a bare hostname is NOT acceptable to PocketBase")
	assert.False(t, SenderUsable("not-an-address"))
	assert.False(t, SenderUsable(""))
}

// TestApply_KeepsTheSenderWhenTheSubmittedOneIsUnusable pins the bug that made
// the forum's Mail page unable to configure anything.
//
// The page posts every setting it renders, including `mail_from`; this
// instance's default for it was upstream's `noreply@localhost`. Writing that into
// `Meta.SenderAddress` failed PocketBase's own validation, which failed the WHOLE
// settings save \u2014 so the relay was never stored and the test button answered
// "mail is not configured" on a form that had been filled in correctly.
func TestApply_KeepsTheSenderWhenTheSubmittedOneIsUnusable(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	before := app.Settings().Meta.SenderAddress
	require.NotEmpty(t, before, "PocketBase ships a default sender")

	require.NoError(t, Apply(app, Settings{
		Enabled: true,
		Host:    "smtp.example.com",
		Port:    587,
		From:    "noreply@localhost",
	}))

	assert.True(t, app.Settings().SMTP.Enabled, "the relay is still configured by the save")
	assert.Equal(t, "smtp.example.com", app.Settings().SMTP.Host)
	assert.Equal(t, before, app.Settings().Meta.SenderAddress,
		"an unusable sender is skipped, not written and not blanked")
}

// TestApply_WritesAUsableSender pins the other half: a real address is stored.
func TestApply_WritesAUsableSender(t *testing.T) {
	app, err := tests.NewTestApp()
	require.NoError(t, err)
	t.Cleanup(app.Cleanup)
	testutil.DisableLogPersistence(app)

	require.NoError(t, Apply(app, Settings{
		Enabled:  true,
		Host:     "smtp.example.com",
		Port:     465,
		From:     "forum@example.com",
		FromName: "Riff Forum",
	}))

	assert.Equal(t, "forum@example.com", app.Settings().Meta.SenderAddress)
	assert.Equal(t, "Riff Forum", app.Settings().Meta.SenderName)
}
