package mail

import (
	"net/mail"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/ozzo-validation/v4/is"
	"github.com/pocketbase/pocketbase/core"
	pbmailer "github.com/pocketbase/pocketbase/tools/mailer"
	"google.golang.org/protobuf/encoding/protojson"

	apiv1 "github.com/incurl/riff/proto/gen/api/v1"
)

// DefaultPort is the submission port used when a caller leaves the port at
// zero. 587 is the STARTTLS port every provider offers; 465 (implicit TLS)
// is selected by setting TLS.
const DefaultPort = 587

// Settings is one SMTP configuration, independent of which admin page wrote it.
type Settings struct {
	// Enabled turns the mailer on. PocketBase falls back to `sendmail` when it
	// is off, which this instance does not want: a disabled mailer must be a
	// no-op rather than a shell-out.
	Enabled bool
	// Host is the SMTP server hostname.
	Host string
	// Port is the SMTP server port.
	Port int
	// Username is the SMTP auth username.
	Username string
	// Password is the SMTP auth password.
	Password string
	// AuthMethod is "PLAIN" (the default) or "LOGIN".
	AuthMethod string
	// TLS selects IMPLICIT TLS (SMTPS, usually port 465). When it is false the
	// connection is plain and STARTTLS is used if the server advertises it,
	// which is what PocketBase's own client does.
	TLS bool
	// LocalName is the EHLO/HELO name some relays (Gmail's) require.
	LocalName string
	// From is the envelope sender address.
	From string
	// FromName is the display name on the From header.
	FromName string
	// ReplyTo is a per-message header, not part of PocketBase's settings; it
	// travels with the message the caller builds.
	ReplyTo string
}

// FromInstanceSetting reads the memos notification email setting.
//
// The row is optional: a missing or unparsable row is the zero (disabled)
// setting rather than an error, because the read side of the settings page
// must keep working on a fresh instance.
func FromInstanceSetting(app core.App) Settings {
	if app == nil {
		return Settings{}
	}

	row, err := app.FindFirstRecordByFilter("instance_settings", "key={:k}", map[string]any{"k": "NOTIFICATION"})
	if err != nil || row == nil {
		return Settings{}
	}

	payload := []byte(row.GetString("payload"))
	if len(payload) == 0 {
		return Settings{}
	}

	body := &apiv1.InstanceSetting_NotificationSetting{}
	if err := protojson.Unmarshal(payload, body); err != nil {
		return Settings{}
	}

	return FromNotificationSetting(body.GetEmail())
}

// FromNotificationSetting maps the proto body onto the settings.
//
// `use_ssl` is IMPLICIT TLS and `use_tls` is opportunistic STARTTLS, which is
// exactly the split PocketBase's `TLS` flag expresses: `TLS: true` dials with
// TLS, `TLS: false` connects plainly and upgrades only when the server offers
// it.
func FromNotificationSetting(email *apiv1.InstanceSetting_NotificationSetting_EmailSetting) Settings {
	if email == nil {
		return Settings{}
	}

	port := int(email.GetSmtpPort())
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}

	return Settings{
		Enabled:    email.GetEnabled(),
		Host:       strings.TrimSpace(email.GetSmtpHost()),
		Port:       port,
		Username:   email.GetSmtpUsername(),
		Password:   email.GetSmtpPassword(),
		AuthMethod: pbmailer.SMTPAuthPlain,
		TLS:        email.GetUseSsl(),
		From:       strings.TrimSpace(email.GetFromEmail()),
		FromName:   strings.TrimSpace(email.GetFromName()),
		ReplyTo:    strings.TrimSpace(email.GetReplyTo()),
	}
}

// FromApp reads PocketBase's own configuration.
func FromApp(app core.App) Settings {
	if app == nil {
		return Settings{}
	}

	settings := app.Settings()

	return Settings{
		Enabled:    settings.SMTP.Enabled,
		Host:       settings.SMTP.Host,
		Port:       settings.SMTP.Port,
		Username:   settings.SMTP.Username,
		Password:   settings.SMTP.Password,
		AuthMethod: settings.SMTP.AuthMethod,
		TLS:        settings.SMTP.TLS,
		LocalName:  settings.SMTP.LocalName,
		From:       settings.Meta.SenderAddress,
		FromName:   settings.Meta.SenderName,
	}
}

// SenderUsable reports whether PocketBase will accept an address as the
// instance's sender.
//
// It is PocketBase's OWN rule — `is.EmailFormat`, the validator its
// `Settings.Validate` applies to `Meta.SenderAddress` — imported rather than
// re-derived, so the form and the save cannot disagree about what is acceptable.
// The rule wants a DOTTED domain, which is why upstream Flarum's default sender
// (`noreply@localhost`) is refused here while any hostname is fine to PHP's mail
// transport.
func SenderUsable(address string) bool {
	address = strings.TrimSpace(address)
	// An EMPTY value is not an address, even though ozzo's format rule passes
	// it (`Required` is the rule that refuses it, and this helper answers "can
	// this be written?", not "is the whole settings record valid?").
	return address != "" && is.EmailFormat.Validate(address) == nil
}

// Apply stores the settings in PocketBase.
//
// The app's settings are cloned, mutated and saved: PocketBase's own system
// hook reloads them after the save, so the very next `NewMailClient()` — the
// one the "send test email" button triggers — sees the new values without a
// restart.
//
// An unset `From` keeps the address PocketBase already has (so a caller that
// only configures the relay does not wipe the sender), and an unset
// `AuthMethod` becomes PLAIN, which is what PocketBase documents.
func Apply(app core.App, settings Settings) error {
	if app == nil {
		return errors.New("mail: nil app")
	}

	clone, err := app.Settings().Clone()
	if err != nil {
		return errors.Wrap(err, "mail: the settings could not be cloned")
	}

	port := settings.Port
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}
	authMethod := settings.AuthMethod
	if authMethod == "" {
		authMethod = pbmailer.SMTPAuthPlain
	}

	// AN ENABLED MAILER WITHOUT A HOST IS A DISABLED ONE. PocketBase's own
	// validation refuses the combination ("host: cannot be blank"), and a save
	// that fails is worse than an inert mailer: the operator filling the form in
	// top-to-bottom saves before typing the host. Normalising here keeps the
	// form usable and keeps the mailer a NO-OP — not a `sendmail` fallback,
	// which is what PocketBase uses when SMTP is off and this instance does not
	// want.
	clone.SMTP.Enabled = settings.Enabled && strings.TrimSpace(settings.Host) != ""
	clone.SMTP.Host = settings.Host
	clone.SMTP.Port = port
	clone.SMTP.Username = settings.Username
	clone.SMTP.Password = settings.Password
	clone.SMTP.AuthMethod = authMethod
	clone.SMTP.TLS = settings.TLS
	clone.SMTP.LocalName = settings.LocalName

	// THE SENDER IDENTITY IS ONLY WRITTEN WHEN IT IS USABLE, AND ONLY WHEN THE
	// MAILER IS ON.
	//
	// A DISABLED mailer needs no sender, so the identity is left alone until there
	// is something to send.
	//
	// And PocketBase validates `Meta.SenderAddress` as an email address, which is
	// what made the Mail page unable to configure anything: the form posts every
	// setting it renders, including `mail_from`, and this instance's default for
	// that field is upstream's `noreply@localhost` — a value the validator
	// REFUSES (no dotted domain). Writing it made `app.Save` fail, so the whole
	// settings save answered 422 (`meta: (senderAddress: must be a valid email
	// address.)`), the relay was never stored, and the page's test button then
	// reported “mail is not configured” on a form that had been filled in
	// correctly.
	//
	// An unusable value therefore KEEPS the instance's current sender instead of
	// blanking it: `SenderAddress` is required, so blanking would be a second way
	// to fail the same save, and a mailer with a generic sender still delivers.
	if settings.From != "" && clone.SMTP.Enabled && SenderUsable(settings.From) {
		clone.Meta.SenderAddress = settings.From
	}
	if settings.FromName != "" && clone.SMTP.Enabled {
		clone.Meta.SenderName = settings.FromName
	}

	if err := app.Save(clone); err != nil {
		return errors.Wrap(err, "mail: the settings could not be saved")
	}

	return nil
}

// WithPreservedPassword fills in the instance's current SMTP password when the
// caller submitted none and the relay is unchanged.
//
// BOTH ADMIN FORMS TREAT AN EMPTY PASSWORD AS "KEEP THE ONE YOU HAVE" — the
// memos field says so in its own help text ("leave blank to keep the existing
// SMTP password"), and PocketBase masks the password so the forum's form cannot
// show it at all. Without this rule a second visit to either page silently
// blanks the credential and every send starts failing auth.
//
// The relay comparison is the other half: carrying the old password to a NEW
// host would hand the operator's credential to a server they just typed in.
// A changed host with no password means "this relay needs no auth".
func WithPreservedPassword(app core.App, next Settings) Settings {
	if next.Password != "" {
		return next
	}

	current := FromInstanceSetting(app)
	if current.Host != next.Host || current.Password == "" {
		current = FromApp(app)
	}
	if current.Host != next.Host {
		return next
	}

	next.Password = current.Password
	return next
}

// DefaultFrom is the sender address a message uses when the caller has none.
//
// A message with an empty `From` is not deliverable: the envelope sender is
// what a bouncing server reports to.
func DefaultFrom(app core.App) string {
	if app == nil {
		return ""
	}

	if address := strings.TrimSpace(app.Settings().Meta.SenderAddress); address != "" {
		return address
	}
	return "noreply@localhost"
}

// Address parses a `Name <address>` pair without ever failing the caller.
//
// A malformed stored address must not stop an email from being composed: the
// raw string is kept as the address, and the SMTP server is the authority on
// whether it is acceptable.
func Address(raw, name string) mail.Address {
	raw = strings.TrimSpace(raw)
	name = strings.TrimSpace(name)

	if parsed, err := mail.ParseAddress(raw); err == nil {
		if name != "" {
			parsed.Name = name
		}
		return *parsed
	}

	return mail.Address{Name: name, Address: raw}
}

// Configured reports whether the instance can send email.
//
// "Enabled" alone is not enough: an enabled config with no host would make
// every send fail, and a caller that can see that in advance writes a log line
// instead of a task that retries five times.
func Configured(app core.App) bool {
	if app == nil {
		return false
	}

	settings := app.Settings().SMTP

	return settings.Enabled && strings.TrimSpace(settings.Host) != "" && settings.Port > 0
}

// Client returns the app's mailer.
//
// It is `app.NewMailClient()`, so PocketBase's `OnMailerSend` hooks fire for
// every message the forum and the inbox send — the same observability its own
// system mail has.
func Client(app core.App) pbmailer.Mailer {
	return app.NewMailClient()
}

// ClientFor returns a mailer for an EXPLICIT configuration.
//
// It is the same type `app.NewMailClient()` builds, constructed directly so
// the memos settings page can test the values the operator just typed instead
// of the ones already saved. It deliberately does not fire the app-level send
// hook: nothing is being accepted yet.
func ClientFor(settings Settings) pbmailer.Mailer {
	port := settings.Port
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}

	return &pbmailer.SMTPClient{
		Host:       settings.Host,
		Port:       port,
		Username:   settings.Username,
		Password:   settings.Password,
		TLS:        settings.TLS,
		AuthMethod: settings.AuthMethod,
		LocalName:  settings.LocalName,
	}
}

// Addresses parses a list of bare addresses for a message's To/Cc/Bcc.
func Addresses(raw ...string) []mail.Address {
	out := make([]mail.Address, 0, len(raw))
	for _, address := range raw {
		if strings.TrimSpace(address) == "" {
			continue
		}
		out = append(out, Address(address, ""))
	}
	return out
}
