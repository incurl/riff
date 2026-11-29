package hooks

import (
	"fmt"
	"strings"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/mailer"

	"github.com/incurl/riff/pb/mail"
)

// newMessage builds a message with this instance's sender identity.
//
// Every message the inbox sends goes through here, so the From header is one
// answer rather than a per-builder guess: the address PocketBase is configured
// to send as, with the display name from the same settings.
func (d *EmailDispatcher) newMessage(receiver *core.Record, subject, text string) *mailer.Message {
	settings := mail.FromApp(d.app)

	from := strings.TrimSpace(settings.From)
	if from == "" {
		from = mail.DefaultFrom(d.app)
	}

	return &mailer.Message{
		From:    mail.Address(from, settings.FromName),
		To:      mail.Addresses(receiver.GetString("email")),
		Subject: subject,
		Text:    text,
	}
}

// buildForumNotificationMessage renders a FORUM notification.
//
// Forum rows carry a subject and an excerpt instead of a memos payload
// (`pb/flarum/plugins/likes` and the core write them), so one message covers
// every kind — a reply, a like, a mention — and a new kind needs no change
// here. What the mail adds is the two things a notification row does not
// carry: who caused it, and a link that opens the discussion.
func (d *EmailDispatcher) buildForumNotificationMessage(rec *core.Record, receiver *core.Record) (*mailer.Message, error) {
	subject := strings.TrimSpace(rec.GetString("subject"))
	excerpt := strings.TrimSpace(rec.GetString("excerpt"))
	if subject == "" && excerpt == "" {
		return nil, nil
	}

	url := d.discussionURL(rec.GetString("discussion"))
	if url == "" {
		return nil, nil
	}

	senderName := ""
	if fromID := rec.GetString("from_user"); fromID != "" {
		if from, err := d.app.FindRecordById("users", fromID); err == nil {
			senderName = displayNameOrUsername(from)
		}
	}

	lines := []string{fmt.Sprintf("Hi %s,", displayNameOrUsername(receiver)), ""}
	if senderName != "" && senderName != "there" {
		lines = append(lines, fmt.Sprintf("%s wrote:", senderName), "")
	}
	if subject != "" {
		lines = append(lines, subject, "")
	}
	if excerpt != "" {
		lines = append(lines, excerpt, "")
	}
	lines = append(lines,
		"Open the discussion:",
		url,
		"",
		"You are receiving this because of your notification settings for this forum.",
	)

	mailSubject := fmt.Sprintf("[Riff] %s", subject)
	if subject == "" {
		mailSubject = "[Riff] You have a new notification"
	}

	return d.newMessage(receiver, mailSubject, strings.Join(lines, "\n")), nil
}

// discussionURL links to a forum discussion, or "" when there is no forum.
//
// The route accepts the discussion's id, which is what the notification row
// carries — resolving the slug would need the forum module's repository, and
// this package is deliberately below it.
func (d *EmailDispatcher) discussionURL(discussionID string) string {
	base := d.baseURL()
	if base == "" || discussionID == "" {
		return ""
	}

	path := ""
	if d.profile != nil {
		path = strings.TrimSuffix(strings.TrimSpace(d.profile.ForumBasePath), "/")
	}

	return base + path + "/d/" + discussionID
}
