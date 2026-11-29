package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/mailer"

	"github.com/incurl/riff/pb/mail"
)

// Forum mail settings, and the bridge to PocketBase's mailer.
//
// Upstream Flarum owns its mail transport: `mail_driver` picks a driver
// (`mail`, `smtp`, `log`) and the driver declares its own fields. This port has
// no PHP, and PocketBase already owns an SMTP configuration the whole instance
// shares — so the forum's Mail page is a FORM over that configuration rather
// than a second transport. The five fields below are upstream's `smtp` driver's,
// which is the one that can be honoured.

// mailEncryptionTLS is the `mail_encryption` value for implicit TLS (SMTPS).
//
// The other accepted value is `tls` (opportunistic STARTTLS), and `none`; only
// `ssl` changes the transport, because PocketBase upgrades a plain connection
// whenever the server offers it.
const mailEncryptionTLS = "ssl"

// forumMailDriverFields describes the `smtp` driver's fields.
//
// The admin application builds the form from this map: a string value means a
// text input, a map means a select with those options. A driver whose fields
// are missing renders an empty settings section, which reads as "this driver
// has nothing to configure" — so the fields have to be here.
var forumMailDriverFields = map[string]any{
	"smtp": map[string]any{
		"mail_host":       "",
		"mail_port":       "",
		"mail_username":   "",
		"mail_password":   "",
		"mail_encryption": "",
	},
}

// ForumMailSettingKeys are the settings that describe the mail transport.
//
// They are exported so the settings handler can tell "this save touches mail"
// from "this save touches anything else": a save that only changes the forum
// title must not rewrite the instance's SMTP configuration.
var ForumMailSettingKeys = []string{
	"mail_driver",
	"mail_from",
	"mail_format",
	"mail_host",
	"mail_port",
	"mail_username",
	"mail_password",
	"mail_encryption",
}

// TouchesMailSettings reports whether a saved settings map carries any mail key.
func TouchesMailSettings(settings map[string]any) bool {
	for _, key := range ForumMailSettingKeys {
		if _, ok := settings[key]; ok {
			return true
		}
	}
	return false
}

// MailSettingsFromForum maps the forum's stored settings onto the mailer's.
//
// `stored` is the EFFECTIVE settings map (defaults merged with what the forum
// saved), because a form submits only the fields it shows and the transport
// needs the whole picture: a `mail_host` saved in one visit and a `mail_port`
// in the next must both survive.
func MailSettingsFromForum(stored map[string]any) mail.Settings {
	driver := settingString(stored, "mail_driver")
	host := settingString(stored, "mail_host")

	port := 0
	if raw := settingString(stored, "mail_port"); raw != "" {
		port, _ = strconv.Atoi(raw)
	}
	if port <= 0 || port > 65535 {
		port = mail.DefaultPort
	}

	encryption := strings.ToLower(settingString(stored, "mail_encryption"))

	return mail.Settings{
		// Only the smtp driver can be honoured: this port has no `mail`
		// (sendmail) binary, and a `log` driver would silently swallow mail.
		Enabled:    driver == "smtp" && host != "",
		Host:       host,
		Port:       port,
		Username:   settingString(stored, "mail_username"),
		Password:   settingString(stored, "mail_password"),
		AuthMethod: mailer.SMTPAuthPlain,
		TLS:        encryption == mailEncryptionTLS,
		From:       settingString(stored, "mail_from"),
	}
}

// settingString reads one setting as a trimmed string.
//
// THE COLUMN IS A JSON FIELD, so a stored value arrives as `types.JSONRaw` — raw
// bytes, and for a text setting those bytes are a QUOTED JSON string. A reader
// that handled only Go strings and `[]byte` would read every stored mail setting
// as empty, and the first partial save would then wipe the relay (`mail_host`
// read as "", `Apply` disables the mailer). That is the same trap the settings
// page's own reader documents; this is the mailer's copy of it.
func settingString(settings map[string]any, key string) string {
	value, ok := settings[key]
	if !ok || value == nil {
		return ""
	}

	return settingValueString(value)
}

// settingValueString renders a setting's raw column value.
func settingValueString(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case []byte:
		return settingValueString(decodeJSONValue(typed))
	case json.RawMessage:
		return settingValueString(decodeJSONValue(typed))
	case float64:
		return settingsScalar(typed)
	case bool:
		return settingsScalar(typed)
	default:
		// `types.JSONRaw` is a NAMED []byte type, so it does not match the
		// `[]byte` case above. Marshalling it back to bytes is the portable way
		// to reach the JSON value without importing the type.
		raw, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		decoded := decodeJSONValue(raw)
		if _, isString := decoded.(string); isString {
			return settingValueString(decoded)
		}
		return settingsScalar(decoded)
	}
}

// decodeJSONValue unmarshals a raw column value into a Go value.
func decodeJSONValue(raw []byte) any {
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return strings.TrimSpace(string(raw))
	}
	return decoded
}

// settingsScalar renders a non-string setting value the way the settings table
// stores it.
func settingsScalar(value any) string {
	switch typed := value.(type) {
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		if typed {
			return "1"
		}
		return "0"
	default:
		return ""
	}
}

// applyForumMailSettings stores the forum's mail form in PocketBase's mailer.
//
// A failure is returned to the settings save: the operator changed the mail
// configuration, and a save that reports success while the mailer still has the
// old host is the "control that changes nothing" failure this port keeps
// having to fix.
func (s *Server) applyForumMailSettings(saved map[string]any) error {
	if !TouchesMailSettings(saved) {
		return nil
	}

	stored, err := s.repo.AllSettings()
	if err != nil {
		return errors.Wrap(err, "the settings could not be read back")
	}
	// The saved map is the newest value for each key; merge it over the stored
	// rows so a partial save still yields a complete transport.
	for key, value := range saved {
		stored[key] = value
	}

	next := MailSettingsFromForum(stored)

	// POCKETBASE MASKS THE SMTP PASSWORD, so the Mail page cannot show it and a
	// save submits an empty one. Keeping the stored password while the RELAY is
	// unchanged is what makes a second visit to the form harmless; a changed
	// host with no password means "this relay needs no auth", because carrying
	// the old credentials to a new server would send them to a stranger.
	current := mail.FromApp(s.app)
	if next.Password == "" && next.Host == current.Host {
		next.Password = current.Password
	}

	return mail.Apply(s.app, next)
}

// mailSettingsResource renders GET /api/mail/settings.
//
// The admin page reads `fields` to build the driver form, `sending` to show
// whether mail is going out at all, and `errors` for a per-field complaint. The
// driver list has one entry because only `smtp` can be honoured.
func (s *Server) mailSettingsResource() Document {
	return Document{Data: map[string]any{
		"type": "mailSettings",
		"id":   "mailSettings",
		"attributes": map[string]any{
			"fields":  forumMailDriverFields,
			"sending": mail.Configured(s.app),
			"errors":  map[string]any{},
			// This port has no bounced-message webhook: the provider's own
			// dashboard is the only place a bounce is reported.
			"canReceiveWebhooks":   false,
			"canProvisionWebhooks": false,
			"webhookUrl":           nil,
		},
	}}
}

// sendTestMailHandler serves POST /api/mail/test.
//
// The admin Mail page's "send test email" button posts here and shows a success
// alert, or the request's error. It sends to the CALLER (upstream sends to the
// administrator who clicked), through the instance's mailer, synchronously — a
// test email whose result arrives later is a button that cannot tell you it
// failed.
func (s *Server) sendTestMailHandler(e *core.RequestEvent) error {
	actor, err := s.requireAdmin(e, "You are not allowed to send a test email.")
	if err != nil {
		return fail(e, err)
	}

	if err := sessionCSRF(e); err != nil {
		return fail(e, errForbidden("The request could not be verified."))
	}

	if !mail.Configured(s.app) {
		return fail(e, errForbidden("Mail is not configured: choose the smtp driver and fill in the host."))
	}

	// The forum's `domain.User` deliberately does not carry the email address;
	// the underlying record does, and this is an administrator's own account.
	recipient := ""
	if actor.Record != nil {
		recipient = strings.TrimSpace(actor.Record.GetString("email"))
	}
	if recipient == "" {
		return fail(e, errValidation("Your account has no email address to send the test to."))
	}

	message := &mailer.Message{
		From:    mail.Address(mail.DefaultFrom(s.app), s.app.Settings().Meta.SenderName),
		To:      mail.Addresses(recipient),
		Subject: "[Riff] Test email from the forum",
		Text:    "This is a test email sent from the forum's Mail settings page.",
	}

	if err := mail.Client(s.app).Send(message); err != nil {
		return fail(e, errInternal("The test email could not be sent.", err))
	}

	return s.writeEmpty(e, http.StatusNoContent)
}
