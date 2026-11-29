package hooks

import (
	"context"
	"log/slog"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/internal/profile"
	"github.com/incurl/riff/pb/jobs"
)

// InstallEmailDispatcher binds a post-save hook to the
// `notifications` collection that fires
// EmailDispatcher.DispatchInboxEmail for every new row. It is
// the wiring point main.go uses to opt the running server in
// to email delivery.
//
// A nil dispatcher (the zero value before InstallEmailDispatcher
// runs) is the safe no-op state. Tests that exercise the hook
// chain without going through main.go can leave it nil and the
// hook simply skips the email send, so the inbox path keeps
// working in test environments.
func InstallEmailDispatcher(p *profile.Profile, app core.App) {
	dispatcher = NewEmailDispatcher(p, app, nil)
}

// dispatcher is the package-level email dispatcher installed by
// InstallEmailDispatcher. The after-create hook on the
// `notifications` collection reads from it; a nil value is
// the no-op case.
var dispatcher *EmailDispatcher

// registerNotificationsEmailHook binds the after-create hook that hands a new
// notification to the background queue.
//
// THE QUEUE IS THE PRODUCTION PATH: the task is durable, retried with a
// backoff and visible on the queue dashboard, so a transient SMTP failure no
// longer loses the email. A bare test app installs no queue, and there the hook
// falls back to the old inline dispatch — which keeps the existing dispatcher
// tests meaningful without making them boot a worker pool.
func registerNotificationsEmailHook(app core.App) {
	// BOTH inboxes: the memos one (`notifications`) and the forum's own
	// (`forum_notifications`). They are separate tables — the forum's carries
	// its own kind values and relationships — and one hook cannot serve both
	// because the collection is what tells the dispatcher which row it is
	// looking at.
	for _, collection := range []string{"notifications", "forum_notifications"} {
		collection := collection

		app.OnRecordAfterCreateSuccess(collection).BindFunc(func(e *core.RecordEvent) error {
			defer func() { _ = e.Next() }()
			if dispatcher == nil {
				return nil
			}

			if jobs.FromApp(e.App) != nil {
				if err := jobs.EnqueueEmail(e.App, collection, e.Record.Id); err != nil {
					slog.Warn("notifications_email: could not enqueue the email",
						slog.String("collection", collection),
						slog.String("notification_id", e.Record.Id),
						slog.String("error", err.Error()),
					)
				}
				return nil
			}

			// We deliberately swallow the error. The inbox row
			// already committed; an email send failure is a
			// warn-only path, never a reason to roll anything
			// back.
			_ = dispatcher.DispatchInboxEmail(context.Background(), e.Record)
			return nil
		})
	}
}
