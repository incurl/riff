package hooks

import (
	"context"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/profile"
	"github.com/incurl/riff/pb/mail"

	v1 "github.com/incurl/riff/proto/gen/api/v1"
)

// TestEmailDispatcher_NoInstanceURL_Noop confirms the
// dispatcher is a no-op when the profile has no InstanceURL.
// Even with a valid email setting, an empty URL means the
// message body would have a broken link, so the dispatcher
// skips.
func TestEmailDispatcher_NoInstanceURL_Noop(t *testing.T) {
	app := newHookedAppForHooks(t)
	sender := &fakeSender{}
	d := NewEmailDispatcher(&profile.Profile{}, app, sender.Send)
	require.NoError(t, d.DispatchInboxEmail(context.Background(), nil))
	assert.Equal(t, 0, sender.Count(), "no sender call when InstanceURL is empty")
}

// TestEmailDispatcher_Disabled_Noop: when the email setting
// is not enabled, the dispatcher must not send.
func TestEmailDispatcher_Disabled_Noop(t *testing.T) {
	app := newHookedAppForHooks(t)
	seedNotificationSetting(t, app, &v1.InstanceSetting_NotificationSetting{
		Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
			Enabled: false,
		},
	})
	sender := &fakeSender{}
	d := NewEmailDispatcher(&profile.Profile{InstanceURL: "https://riff.example.com"}, app, sender.Send)
	alice := newUserForHook(t, app, "alice")
	rec := notifFor(t, app, alice.Id, "MEMO_COMMENT", `{"memo":"memos/a","related_memo":"memos/b"}`)
	require.NoError(t, d.DispatchInboxEmail(context.Background(), rec))
	assert.Equal(t, 0, sender.Count(), "no sender call when setting is disabled")
}

// TestEmailDispatcher_Enabled_BuildsAndSends: a complete
// happy path. The dispatcher reads the email setting,
// finds the receiver, builds the message, and hands it to
// the sender. We assert the sender was called once and
// the message body contains the right pieces. We use the
// SPACE_INVITATION kind for this test because the
// MEMO_COMMENT and MEMO_MENTION kinds need real memo rows
// to resolve; the invitation kind is a single payload.
func TestEmailDispatcher_Enabled_BuildsAndSends(t *testing.T) {
	app := newHookedAppForHooks(t)
	seedNotificationSetting(t, app, &v1.InstanceSetting_NotificationSetting{
		Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
			Enabled:   true,
			SmtpHost:  "smtp.example.com",
			SmtpPort:  587,
			FromEmail: "noreply@riff.example.com",
			FromName:  "Riff",
		},
	})
	alice := newUserForHook(t, app, "alice")
	rec := notifFor(t, app, alice.Id, "SPACE_INVITATION", `{"space":{"id":"s1","uid":"labs","title":"Labs","role":"USER"},"from_user":{"id":"u1","username":"bob"}}`)
	sender := &fakeSender{}
	d := NewEmailDispatcher(&profile.Profile{InstanceURL: "https://riff.example.com"}, app, sender.Send)
	require.NoError(t, d.DispatchInboxEmail(context.Background(), rec))
	message, called := sender.Last()
	require.True(t, called, "the sender must be called when settings + receiver are good")

	// The transport is PocketBase's mailer, so the SMTP configuration lives in
	// its own settings rather than on the message.
	settings := mail.FromApp(app)
	assert.True(t, settings.Enabled)
	assert.Equal(t, "smtp.example.com", settings.Host)
	assert.Equal(t, 587, settings.Port)

	assert.Equal(t, "noreply@riff.example.com", message.From.Address)
	require.Len(t, message.To, 1)
	assert.Equal(t, "alice@example.com", message.To[0].Address)
	assert.Contains(t, message.Subject, "bob", "subject should reference the inviter")
	assert.Contains(t, message.Subject, "Labs", "subject should reference the space title")
	assert.Contains(t, message.Text, "riff.example.com", "body should include a URL to the instance")
}

// TestEmailDispatcher_UnconfiguredMailer_Noop pins the state a fresh
// instance is in: no SMTP settings at all means no mail, and no error.
func TestEmailDispatcher_UnconfiguredMailer_Noop(t *testing.T) {
	app := newHookedAppForHooks(t)
	sender := &fakeSender{}
	d := NewEmailDispatcher(&profile.Profile{InstanceURL: "https://riff.example.com"}, app, sender.Send)
	alice := newUserForHook(t, app, "alice")
	rec := notifFor(t, app, alice.Id, "SPACE_INVITATION", `{"space":{"id":"s1","uid":"labs","title":"Labs","role":"USER"},"from_user":{"id":"u1","username":"bob"}}`)

	require.NoError(t, d.DispatchInboxEmail(context.Background(), rec))
	assert.Equal(t, 0, sender.Count(), "no sender call when the mailer is not configured")
}

// TestEmailDispatcher_ForumNotification pins the forum half of the mail path.
//
// The forum has its OWN notifications table (`forum_notifications`, with its
// own kind values and relationship fields), so the worker has to be told which
// one to read — an id alone is ambiguous, and guessing wrong is a silent
// no-op. A forum row carries a subject, an excerpt and a discussion instead of
// a memos payload, and every forum kind shares that shape, so ONE builder
// covers a reply, a like and a mention.
func TestEmailDispatcher_ForumNotification(t *testing.T) {
	app := newHookedAppForHooks(t)
	seedNotificationSetting(t, app, &v1.InstanceSetting_NotificationSetting{
		Email: &v1.InstanceSetting_NotificationSetting_EmailSetting{
			Enabled:   true,
			SmtpHost:  "smtp.example.com",
			SmtpPort:  587,
			FromEmail: "noreply@riff.example.com",
			FromName:  "Riff",
		},
	})

	alice := newUserForHook(t, app, "alice")
	bob := newUserForHook(t, app, "bob")

	// The forum collection, built here because a bare hooks test app installs
	// only the host's migrations. The fields are the ones the real migration
	// creates.
	collection := core.NewBaseCollection("forum_notifications")
	collection.Fields.Add(&core.TextField{Name: "user"})
	collection.Fields.Add(&core.TextField{Name: "type"})
	collection.Fields.Add(&core.TextField{Name: "discussion"})
	collection.Fields.Add(&core.TextField{Name: "subject"})
	collection.Fields.Add(&core.TextField{Name: "excerpt"})
	collection.Fields.Add(&core.TextField{Name: "from_user"})
	require.NoError(t, app.Save(collection))

	row := core.NewRecord(collection)
	row.Set("user", alice.Id)
	row.Set("type", "postLiked")
	row.Set("discussion", "discussion-1")
	row.Set("subject", "bob liked your post")
	row.Set("excerpt", "a great patch")
	row.Set("from_user", bob.Id)
	require.NoError(t, app.Save(row))

	sender := &fakeSender{}
	d := NewEmailDispatcher(&profile.Profile{
		InstanceURL:   "https://riff.example.com",
		ForumBasePath: "/forum",
	}, app, sender.Send)

	require.NoError(t, d.DeliverNotificationEmail(context.Background(), row.Id, "forum_notifications"))

	message, called := sender.Last()
	require.True(t, called, "a forum notification must produce an email")
	assert.Equal(t, "noreply@riff.example.com", message.From.Address)
	assert.Equal(t, "alice@example.com", message.To[0].Address)
	assert.Contains(t, message.Subject, "bob liked your post")
	assert.Contains(t, message.Text, "a great patch", "the excerpt is what tells the reader what happened")
	assert.Contains(t, message.Text, "https://riff.example.com/forum/d/discussion-1",
		"the mail must link at the discussion it is about")
}

// TestNotificationEmailAllowed_ReadsTheForumPreference pins the per-channel
// check, including the JSON-column trap it is written against.
//
// `forum_user_profiles.preferences` is a JSON field, so it arrives as raw bytes
// rather than a map; a reader that only handled the map would read every profile
// as having no preferences and email everybody who turned email off.
func TestNotificationEmailAllowed_ReadsTheForumPreference(t *testing.T) {
	app := newHookedAppForHooks(t)
	alice := newUserForHook(t, app, "alice")

	// No profile collection at all: the answer is "on", because a memos
	// notification kind has no forum preference and mail must not vanish.
	assert.True(t, notificationEmailAllowed(app, alice.Id, "MEMO_COMMENT"))

	collection := core.NewBaseCollection(forumProfilesCollection)
	collection.Fields.Add(&core.TextField{Name: "user"})
	collection.Fields.Add(&core.JSONField{Name: "preferences"})
	require.NoError(t, app.Save(collection))

	profile := core.NewRecord(collection)
	profile.Set("user", alice.Id)
	profile.Set("preferences", map[string]any{
		"notify_postLiked_alert": true,
		"notify_postLiked_email": false,
	})
	require.NoError(t, app.Save(profile))

	assert.False(t, notificationEmailAllowed(app, alice.Id, "postLiked"),
		"the email channel is off even though the alert is on")
	assert.True(t, notificationEmailAllowed(app, alice.Id, "postMentioned"),
		"a kind with no key keeps the default, which is on")
}
