package hooks

import (
	"log/slog"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/mail"
)

// registerMailSettingsSync applies the stored memos email setting to
// PocketBase's mailer on boot.
//
// PocketBase owns the SMTP configuration, and the memos settings page writes it
// when the operator saves. That covers a save made by THIS binary. It does not
// cover an instance upgraded from the old one, whose mail configuration exists
// only as an `instance_settings` row: without this sweep that instance would
// stop sending email on the upgrade, with the settings still visible in the
// form — the "control that changes nothing" failure again.
//
// It only fills an EMPTY mailer. If PocketBase already has a live configuration
// (written by this binary, by the forum's Mail page, or by hand in the
// dashboard), the stored memos row is stale by definition and must not
// overwrite it.
func registerMailSettingsSync(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		defer func() { _ = e.Next() }()

		if mail.Configured(e.App) {
			return nil
		}

		settings := mail.FromInstanceSetting(e.App)
		if !settings.Enabled || settings.Host == "" {
			return nil
		}

		if err := mail.Apply(e.App, settings); err != nil {
			slog.Warn("mail: the stored email setting could not be applied",
				slog.String("error", err.Error()))
			return nil
		}

		slog.Info("mail: applied the stored email setting to PocketBase's mailer",
			slog.String("host", settings.Host))

		return nil
	})
}
