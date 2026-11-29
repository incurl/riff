package hooks

import (
	"context"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/jobs"
)

// Workers returns the implementations of the queue's tasks.
//
// The queue engine (pb/jobs) owns the durability, the retries and the
// dashboard; this package owns WHAT the work does, because it owns the data
// those tasks touch. main.go hands this value to jobs.Install, which closes the
// loop without either package importing the other's vocabulary.
func Workers(app core.App) jobs.Workers {
	return jobs.Workers{
		Email:       emailWorker{},
		Webhook:     webhookWorker{app: app},
		MemoLinks:   memoLinkWorker{app: app},
		MotionMedia: motionMediaWorker{app: app},
	}
}

// emailWorker delivers notification emails.
//
// The dispatcher is the package-level one [InstallEmailDispatcher] installs,
// which is why it is not a field: there is one per process, exactly as there
// was before the queue existed.
type emailWorker struct{}

// DeliverNotificationEmail implements jobs.EmailWorker.
func (emailWorker) DeliverNotificationEmail(ctx context.Context, notificationID, collection string) error {
	if dispatcher == nil {
		return nil
	}
	return dispatcher.DeliverNotificationEmail(ctx, notificationID, collection)
}

// webhookWorker delivers user webhooks.
type webhookWorker struct {
	app core.App
}

// DeliverWebhook implements jobs.WebhookWorker.
func (w webhookWorker) DeliverWebhook(_ context.Context, deliveryID string) (time.Duration, error) {
	return deliverWebhookDelivery(w.app, deliveryID)
}

// memoLinkWorker fetches link previews.
type memoLinkWorker struct {
	app core.App
}

// FetchMemoLinks implements jobs.MemoLinkWorker.
func (w memoLinkWorker) FetchMemoLinks(_ context.Context, memoID string) error {
	return refreshMemoLinks(w.app, memoID)
}

// motionMediaWorker inspects attachments.
type motionMediaWorker struct {
	app core.App
}

// InspectMotionMedia implements jobs.MotionMediaWorker.
func (w motionMediaWorker) InspectMotionMedia(_ context.Context, collection, recordID string) error {
	return inspectMotionMedia(w.app, collection, recordID)
}
