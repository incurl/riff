package subscriptions

import (
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/repository"
)

// State is one reader's relationship with one discussion.
//
// It is upstream's `Discussion\UserState`: the subscription and the read
// position, together, because they are one answer to one question.
type State struct {
	// DiscussionID is the discussion the state belongs to.
	DiscussionID string
	// UserID is the account the state belongs to.
	UserID string
	// Subscription is `follow`, `ignore` or empty.
	//
	// Empty means the reader has no subscription — not "not following"
	// as a third state, but the ABSENCE of one, which is what upstream's
	// nullable enum means and what the frontend branches on
	// (`discussion.subscription() || 'none'`).
	Subscription string
	// LastReadPostNumber is the last post the reader has read.
	//
	// Zero means the reader has read nothing in the discussion.
	LastReadPostNumber int
}

// Follows reports whether the state is a `follow`.
func (s State) Follows() bool { return s.Subscription == SubscriptionFollow }

// Ignores reports whether the state is an `ignore`.
func (s State) Ignores() bool { return s.Subscription == SubscriptionIgnore }

// stateFor returns the reader's state for one discussion.
//
// A reader with no row is not an error: it is a reader with no
// subscription and nothing read, which is every reader's state before they
// touch anything. The zero value is the answer.
func (p *Plugin) stateFor(app core.App, discussionID, userID string) (State, error) {
	if discussionID == "" || userID == "" {
		return State{}, nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return State{}, errors.Wrap(err, "subscriptions: the state collection is missing")
	}

	record, err := app.FindFirstRecordByFilter(collection,
		"discussion = {:discussion} && user = {:user}",
		map[string]any{"discussion": discussionID, "user": userID},
	)
	if err != nil {
		// No row: the reader has no subscription here.
		return State{DiscussionID: discussionID, UserID: userID}, nil //nolint:nilerr // an absent state is not an error
	}

	return stateFromRecord(record), nil
}

// stateFromRecord projects a state record.
func stateFromRecord(record *core.Record) State {
	return State{
		DiscussionID:       record.GetString("discussion"),
		UserID:             record.GetString("user"),
		Subscription:       record.GetString("subscription"),
		LastReadPostNumber: record.GetInt("last_read_post_number"),
	}
}

// statesForDiscussion returns the reader's states for a set of discussions.
//
// It is the BATCHED read: a page of twenty discussions is rendered with one
// query, not twenty. The frontend draws a subscription badge on every
// discussion of a listing, so a per-discussion read would be twenty reads
// for one page — and the page already knows every id it is about to render.
func (p *Plugin) statesForDiscussion(app core.App, discussionIDs []string, userID string) (map[string]State, error) {
	states := make(map[string]State, len(discussionIDs))
	if userID == "" || len(discussionIDs) == 0 {
		return states, nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return states, errors.Wrap(err, "subscriptions: the state collection is missing")
	}

	placeholders := make([]string, 0, len(discussionIDs))
	params := dbx.Params{"user": userID}
	for index, id := range discussionIDs {
		placeholders = append(placeholders, "{:discussion"+itoa(index)+"}")
		params["discussion"+itoa(index)] = id
	}

	var records []*core.Record
	err = app.RecordQuery(collection).
		AndWhere(dbx.NewExp("user = {:user} && discussion IN ("+strings.Join(placeholders, ", ")+")", params)).
		All(&records)
	if err != nil {
		return states, errors.Wrap(err, "subscriptions: the states could not be read")
	}

	for _, record := range records {
		state := stateFromRecord(record)
		states[state.DiscussionID] = state
	}

	return states, nil
}

// saveState writes the reader's state for a discussion.
//
// It is the ONE write path, and it is an UPSERT: a reader with no row gets
// one, and a reader with one has it updated. The row is found by the pair,
// which is the same pair the unique index guards.
//
// The subscription and the read position are written together, because a
// reader can change both in one request — upstream's own test
// (`can_subscribe_while_marking_an_unread_discussion_as_read`) does exactly
// that, and a save that handled one and dropped the other would lose half
// the answer.
//
// A state with neither a subscription nor a read position is DELETED rather
// than stored: a row that says nothing is a row nobody asked for, and it
// would keep the pair occupied against a reader who has moved on.
func (p *Plugin) saveState(app core.App, state State) error {
	if state.DiscussionID == "" || state.UserID == "" {
		return nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return errors.Wrap(err, "subscriptions: the state collection is missing")
	}

	existing, err := app.FindFirstRecordByFilter(collection,
		"discussion = {:discussion} && user = {:user}",
		map[string]any{"discussion": state.DiscussionID, "user": state.UserID},
	)
	if err != nil {
		existing = nil
	}

	if state.Subscription == "" && state.LastReadPostNumber == 0 {
		if existing != nil {
			if err := app.Delete(existing); err != nil {
				return errors.Wrap(err, "subscriptions: the state could not be removed")
			}
		}
		return nil
	}

	record := existing
	if record == nil {
		record = core.NewRecord(collection)
		record.Set("discussion", state.DiscussionID)
		record.Set("user", state.UserID)
	}

	if state.Subscription == "" {
		record.Set("subscription", "")
	} else {
		record.Set("subscription", state.Subscription)
	}
	record.Set("last_read_post_number", state.LastReadPostNumber)

	if err := app.Save(record); err != nil {
		return errors.Wrap(err, "subscriptions: the state could not be saved")
	}
	return nil
}

// followers returns the accounts that follow a discussion.
//
// It is the notification's recipient set: the readers whose subscription
// is `follow`.
//
// The author of the post is NOT excluded here — the caller decides that,
// because upstream excludes the poster only from the NOTIFICATION, and the
// same query answers both questions.
func (p *Plugin) followers(app core.App, discussionID string) ([]string, error) {
	if discussionID == "" {
		return nil, nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return nil, errors.Wrap(err, "subscriptions: the state collection is missing")
	}

	var records []*core.Record
	err = app.RecordQuery(collection).
		AndWhere(dbx.HashExp{"discussion": discussionID, "subscription": SubscriptionFollow}).
		All(&records)
	if err != nil {
		return nil, errors.Wrap(err, "subscriptions: the followers could not be read")
	}

	followers := make([]string, 0, len(records))
	for _, record := range records {
		if userID := record.GetString("user"); userID != "" {
			followers = append(followers, userID)
		}
	}

	return followers, nil
}

// followedDiscussionIDs returns the ids of the discussions a reader
// follows.
//
// It answers the `filter[subscription]=follow` listing: the reader's own
// followed discussions, as a SET, so the listing can ask for "these ids"
// rather than for a join.
//
// The set is read as ids and not as rows because the listing only needs to
// know WHICH discussions, and a `find` on a page of twenty is twenty rows
// the listing will read anyway.
func (p *Plugin) followedDiscussionIDs(app core.App, userID, subscription string) ([]string, error) {
	if userID == "" || subscription == "" {
		return nil, nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return nil, errors.Wrap(err, "subscriptions: the state collection is missing")
	}

	var records []*core.Record
	err = app.RecordQuery(collection).
		AndWhere(dbx.HashExp{"user": userID, "subscription": subscription}).
		All(&records)
	if err != nil {
		return nil, errors.Wrap(err, "subscriptions: the subscriptions could not be read")
	}

	ids := make([]string, 0, len(records))
	for _, record := range records {
		if id := record.GetString("discussion"); id != "" {
			ids = append(ids, id)
		}
	}

	return ids, nil
}

// ignoredDiscussionIDs returns the ids of the discussions a reader
// ignores.
//
// It answers upstream's `HideIgnoredFromAllDiscussionsPage`: the
// all-discussions page drops the discussions the reader has muted.
func (p *Plugin) ignoredDiscussionIDs(app core.App, userID string) ([]string, error) {
	return p.followedDiscussionIDs(app, userID, SubscriptionIgnore)
}

// itoa formats a small integer, for the bound parameter names.
//
// The names have to be UNIQUE per clause: dbx binds a name once, and a
// repeated name binds every clause to the later value — which is how a
// filter that should match two different discussions matches neither.
func itoa(value int) string {
	if value == 0 {
		return "0"
	}

	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}

// preference reads one of the reader's subscription preferences.
//
// The preferences live in the account's forum profile, and they are the
// reader's own — the three switches upstream registers
// (`followAfterReply`, `followAfterCreate` and
// `flarum-subscriptions.notify_for_all_posts`).
//
// The profile's `preferences` column is a JSON field, so a value arrives
// as raw JSON bytes rather than as a map, and the reader has to accept
// every shape the column can carry. A reader that only handled a map would
// read EVERY account as having no preferences, so every switch would read
// as off.
func (p *Plugin) preference(app core.App, userID, key string) bool {
	if userID == "" || key == "" {
		return false
	}

	profile, err := p.repo.FindUserProfile(userID)
	if err != nil || profile == nil {
		return false
	}

	value, ok := profile.Preferences[key]
	if !ok {
		return false
	}

	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != "" && typed != "0" && typed != "false"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return false
	}
}
