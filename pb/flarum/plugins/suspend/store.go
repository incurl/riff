package suspend

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"
)

// suspension reads an account's suspension.
//
// A missing account, or one that predates the columns, reads as "not
// suspended" rather than as an error: the attributes are rendered with
// every user in a feed, and a feed must not fail because one record is
// odd.
// suspension returns an account's suspension: when it ends, the message it
// shows and the reason.
//
// The read is MEMOIZED in the request context: the suspension is asked
// about for EVERY account a page renders, and each ask read the account
// row — so a listing read the `users` table once per account on top of the
// read the account's own projection already made.
func suspension(ctx context.Context, app core.App, userID string) (until time.Time, message, reason string, err error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"suspend.suspension:"+userID,
		func() (any, error) {
			until, message, reason, err := readSuspension(app, userID)
			if err != nil {
				return nil, err
			}
			return suspensionState{until: until, message: message, reason: reason}, nil
		},
	)
	if err != nil {
		return time.Time{}, "", "", err
	}

	state, ok := value.(suspensionState)
	if !ok {
		// A cache that held something else is a bug, not a state to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return readSuspension(app, userID)
	}

	return state.until, state.message, state.reason, nil
}

// suspensionState is one account's suspension.
type suspensionState struct {
	until   time.Time
	message string
	reason  string
}

// readSuspension reads the suspension off the account row.
func readSuspension(app core.App, userID string) (time.Time, string, string, error) {
	collection, err := app.FindCollectionByNameOrId(repository.SharedUsersCollection)
	if err != nil {
		return time.Time{}, "", "", errors.Wrap(err, "suspend: the shared users collection is missing")
	}

	record, err := app.FindRecordById(collection, userID)
	if err != nil {
		return time.Time{}, "", "", nil //nolint:nilerr // an unknown account is simply not suspended
	}

	return record.GetDateTime(suspendedUntilField).Time(), record.GetString(messageField), record.GetString(reasonField), nil
}
