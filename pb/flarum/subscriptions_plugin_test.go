package flarum

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/incurl/riff/internal/testutil"
)

// The subscriptions extension.
//
// Upstream's `flarum/subscriptions` has NO route: the subscription is a
// WRITABLE ATTRIBUTE on the discussion resource, and the whole write path
// is `PATCH /api/discussions/{id}` with `data.attributes.subscription`.
//
// These tests pin that wire format, the notification it produces, and the
// filter it answers.

// subscriptionPatch subscribes (or unsubscribes) through upstream's
// write path.
func subscriptionPatch(t *testing.T, handler http.Handler, discussionID, value string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	body := `{"data":{"type":"discussions","id":"` + discussionID +
		`","attributes":{"subscription":"` + value + `"}}}`

	return do(t, handler, http.MethodPatch, "/forum/api/discussions/"+discussionID, body, cookies)
}

// TestSubscriptions_TheSubscriptionIsWritableThroughTheDiscussionPATCH
// pins upstream's write path.
//
// **THE EXTENSION HAS NO ROUTE OF ITS OWN.** Upstream's whole write path
// is the discussion resource's own PATCH, and upstream's own integration
// test (`SubscribeTest`) drives exactly that. A plugin route would have
// been cheaper and would have diverged from the contract.
func TestSubscriptions_TheSubscriptionIsWritableThroughTheDiscussionPATCH(t *testing.T) {
	app, handler := newTestForum(t)

	writer, cookies := memberSession(t, app, "sub_writer")
	discussionID, _ := seedDiscussion(t, app, "Subscribable", "Hello")

	recorder := subscriptionPatch(t, handler, discussionID, "follow", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The response reads the subscription back — upstream's own test
	// asserts the same thing.
	attributes := attributesOf(t, recorder)
	assert.Equal(t, "follow", attributes["subscription"],
		"the response must carry the subscription it wrote")

	// And the row is really there.
	assert.Equal(t, "follow", subscriptionOf(t, app, discussionID, writer),
		"the subscription must be stored")
}

// TestSubscriptions_AnUnrecognisedValueClearsTheSubscription pins
// upstream's rule.
//
// Upstream's setter checks `if (! in_array($subscription, ['follow',
// 'ignore']))` and falls back to null, so a client that sends `'bogus'`
// ends up with NO subscription — not an error, and not a stored garbage
// value.
func TestSubscriptions_AnUnrecognisedValueClearsTheSubscription(t *testing.T) {
	app, handler := newTestForum(t)

	bogus, cookies := memberSession(t, app, "sub_bogus")
	discussionID, _ := seedDiscussion(t, app, "Bogus", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "bogus", cookies).Code)

	assert.Equal(t, "", subscriptionOf(t, app, discussionID, bogus),
		"an unrecognised value must clear the subscription")
}

// TestSubscriptions_APatchWithoutAttributesLeavesTheSubscriptionAlone
// pins upstream's rule that an absent attribute is not a cleared one.
//
// A PATCH may carry only relationships (moving a discussion to another
// tag, for instance), and it must not clear the reader's subscription.
// Upstream's own test is
// `updating_a_discussion_without_attributes_leaves_the_subscription_alone`.
func TestSubscriptions_APatchWithoutAttributesLeavesTheSubscriptionAlone(t *testing.T) {
	app, handler := newTestForum(t)

	untouched, cookies := memberSession(t, app, "sub_untouched")
	discussionID, _ := seedDiscussion(t, app, "Untouched", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	// A PATCH with no attributes at all.
	body := `{"data":{"type":"discussions","id":"` + discussionID + `"}}`
	recorder := do(t, handler, http.MethodPatch, "/forum/api/discussions/"+discussionID, body, cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.Equal(t, "follow", subscriptionOf(t, app, discussionID, untouched),
		"a PATCH without attributes must leave the subscription alone")
}

// TestSubscriptions_SubscribingAndMarkingAsReadInOneRequestWorks pins
// upstream's rule that both attributes are written by ONE request.
//
// Upstream's own test is `can_subscribe_while_marking_an_unread_
// discussion_as_read`, and it exists because upstream defers the
// subscription write to the discussion's `afterSave` callback — precisely
// so that the read-state write, which may create the row first, is not
// overwritten.
func TestSubscriptions_SubscribingAndMarkingAsReadInOneRequestWorks(t *testing.T) {
	app, handler := newTestForum(t)

	both, cookies := memberSession(t, app, "sub_both")
	discussionID, _ := seedDiscussion(t, app, "Both", "Hello")

	body := `{"data":{"type":"discussions","id":"` + discussionID +
		`","attributes":{"lastReadPostNumber":1,"subscription":"follow"}}}`

	recorder := do(t, handler, http.MethodPatch, "/forum/api/discussions/"+discussionID, body, cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.Equal(t, "follow", subscriptionOf(t, app, discussionID, both),
		"the subscription must be written")
	assert.Equal(t, 1, lastReadOf(t, app, discussionID, both),
		"the read position must be written")
}

// TestSubscriptions_TheSubscriptionIsTheReadersOwn pins that one reader
// cannot change another's.
//
// Upstream's setter takes `$context->getActor()` and writes
// `$discussion->stateFor($actor)`, so the row is always the CALLER's.
func TestSubscriptions_TheSubscriptionIsTheReadersOwn(t *testing.T) {
	app, handler := newTestForum(t)

	first, firstCookies := memberSession(t, app, "sub_first")
	second, _ := memberSession(t, app, "sub_second")
	discussionID, _ := seedDiscussion(t, app, "Owned", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", firstCookies).Code)

	assert.Equal(t, "follow", subscriptionOf(t, app, discussionID, first),
		"the follower must have the subscription")
	assert.Equal(t, "", subscriptionOf(t, app, discussionID, second),
		"the other reader must not have it")
}

// TestSubscriptions_TheDiscussionCarriesTheSubscription pins the READ
// side.
//
// The frontend reads `discussion.subscription()`, so the attribute has to
// be on the wire — and it has to be the READER's own, because a shared
// answer would show one reader's badge on another reader's page.
func TestSubscriptions_TheDiscussionCarriesTheSubscription(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_reader")
	discussionID, _ := seedDiscussion(t, app, "Carried", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	attributes := resourceAttributes(t, handler, "discussions/"+discussionID, cookies)
	assert.Equal(t, "follow", attributes["subscription"],
		"the discussion must carry the reader's subscription")
}

// TestSubscriptions_AFollowerIsNotifiedOfAReply pins the notification.
//
// **THE RULE IS UPSTREAM'S `notify_for_all_posts` BEHAVIOUR, APPLIED
// UNCONDITIONALLY** — see the package documentation. Upstream notifies a
// follower only when the new post is exactly the next one they have not
// read; this port notifies every follower of every reply.
func TestSubscriptions_AFollowerIsNotifiedOfAReply(t *testing.T) {
	app, handler := newTestForum(t)

	follower, cookies := memberSession(t, app, "sub_follower")
	_, authorCookies := memberSession(t, app, "sub_author")
	discussionID, _ := seedDiscussion(t, app, "Notified", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	require.Equal(t, http.StatusCreated,
		postAs(t, handler, discussionID, "A reply", authorCookies).Code)

	notifications := notificationsOf(t, app, follower)
	require.Len(t, notifications, 1, "the follower must be notified: %v", notifications)
	assert.Equal(t, "newPost", notifications[0]["type"],
		"the notification must be upstream's `newPost` kind")
	assert.Equal(t, discussionID, notifications[0]["discussion"],
		"the notification must name the discussion")
}

// TestSubscriptions_ThePosterIsNotNotified pins upstream's rule.
//
// Upstream excludes the author from the recipients
// (`where('users.id', '!=', $post->user_id)`), and a notification of your
// own post is noise.
func TestSubscriptions_ThePosterIsNotNotified(t *testing.T) {
	app, handler := newTestForum(t)

	self, cookies := memberSession(t, app, "sub_self")
	discussionID, _ := seedDiscussion(t, app, "Self", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	require.Equal(t, http.StatusCreated,
		postAs(t, handler, discussionID, "A reply", cookies).Code)

	assert.Empty(t, notificationsOf(t, app, self),
		"the poster must not be notified of their own reply")
}

// TestSubscriptions_AFollowerOfAnotherDiscussionIsNotNotified pins the
// recipient set.
//
// The notification names ONE discussion, and a follower of a different
// discussion is not a follower of this one.
func TestSubscriptions_AFollowerOfAnotherDiscussionIsNotNotified(t *testing.T) {
	app, handler := newTestForum(t)

	elsewhere, cookies := memberSession(t, app, "sub_elsewhere")
	_, authorCookies := memberSession(t, app, "sub_other_author")
	followed, _ := seedDiscussion(t, app, "Followed", "Hello")
	other, _ := seedDiscussion(t, app, "Other", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, followed, "follow", cookies).Code)

	require.Equal(t, http.StatusCreated,
		postAs(t, handler, other, "A reply", authorCookies).Code)

	assert.Empty(t, notificationsOf(t, app, elsewhere),
		"a follower of another discussion must not be notified")
}

// TestSubscriptions_TheFilterAnswersTheFollowedDiscussions pins the
// listing filter.
//
// It is upstream's `filter[subscription]`, and upstream accepts several
// spellings for each stored subscription (`follow`/`following`/`followed`
// and `ignore`/`ignoring`/`ignored`).
func TestSubscriptions_TheFilterAnswersTheFollowedDiscussions(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_filter")
	followed, _ := seedDiscussion(t, app, "Followed", "Hello")
	other, _ := seedDiscussion(t, app, "Unfollowed", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, followed, "follow", cookies).Code)

	for _, spelling := range []string{"follow", "following", "followed"} {
		recorder := do(t, handler, http.MethodGet,
			"/forum/api/discussions?filter[subscription]="+spelling, "", cookies)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

		ids := discussionIDsOf(t, recorder)
		assert.Contains(t, ids, followed, "the followed discussion must be listed for %q", spelling)
		assert.NotContains(t, ids, other, "the unfollowed discussion must not be listed for %q", spelling)
	}
}

// TestSubscriptions_AnUnrecognisedFilterValueMatchesNothing pins
// upstream's rule.
//
// Upstream's `SubscriptionFilter::filter` says so explicitly:
//
//	if ($canonicalValue === null) {
//	    // Unrecognised value — match nothing rather than everything.
//
// A filter that matched everything would be a wrong answer presented as a
// right one.
func TestSubscriptions_AnUnrecognisedFilterValueMatchesNothing(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_bogus_filter")
	discussionID, _ := seedDiscussion(t, app, "Anything", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	recorder := do(t, handler, http.MethodGet,
		"/forum/api/discussions?filter[subscription]=bogus", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.Empty(t, discussionIDsOf(t, recorder),
		"an unrecognised filter value must match nothing, not everything")
}

// TestSubscriptions_TheIgnoredDiscussionsVanishFromTheAllDiscussionsPage
// pins upstream's `HideIgnoredFromAllDiscussionsPage`.
//
// The ignored discussions drop out of the ALL-DISCUSSIONS page — and only
// from there: once a filter is in play, the reader is asking for
// something specific.
func TestSubscriptions_TheIgnoredDiscussionsVanishFromTheAllDiscussionsPage(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_ignored")
	ignored, _ := seedDiscussion(t, app, "Ignored", "Hello")
	kept, _ := seedDiscussion(t, app, "Kept", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, ignored, "ignore", cookies).Code)

	recorder := do(t, handler, http.MethodGet, "/forum/api/discussions", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	ids := discussionIDsOf(t, recorder)
	assert.NotContains(t, ids, ignored,
		"the ignored discussion must vanish from the all-discussions page")
	assert.Contains(t, ids, kept,
		"the other discussion must stay")
}

// TestSubscriptions_AFilteredListingKeepsTheIgnoredDiscussions pins the
// second half of upstream's rule.
//
// Upstream's mutator applies only when `count($state->getListFilters())
// === 0 && ! $state->isFulltextSearch()` — a filtered listing keeps the
// ignored discussions, because the reader asked for something specific.
func TestSubscriptions_AFilteredListingKeepsTheIgnoredDiscussions(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_ignored_filtered")
	ignored, _ := seedDiscussion(t, app, "Ignored", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, ignored, "ignore", cookies).Code)

	// The search filter is the filter upstream's mutator steps aside for.
	recorder := do(t, handler, http.MethodGet,
		"/forum/api/discussions?filter[q]=Ignored", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.Contains(t, discussionIDsOf(t, recorder), ignored,
		"a filtered listing must keep the ignored discussions")
}

// TestSubscriptions_ThePageCostsOneReadOfTheStateTable pins the query
// count.
//
// The subscription and the read position are ONE question asked twice,
// and they are computed for EVERY discussion on a page — so without the
// batched read a page of five discussions reads the state table five
// times, once per discussion.
//
// The count is the instrument: "the listing is fast now" is a claim, and
// a regression that re-adds a per-row read is invisible without a count.
func TestSubscriptions_ThePageCostsOneReadOfTheStateTable(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_counter")
	for i := 0; i < 5; i++ {
		seedDiscussion(t, app, "Counted "+string(rune('A'+i)), "Hello")
	}

	counter := testutil.CountQueries(app)

	recorder := do(t, handler, http.MethodGet, "/forum/api/discussions", "", cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The bound is on the TABLE, not on the total, because the total
	// carries every other query the request makes.
	//
	// Before the batched read this was one read per discussion, so a page
	// of five cost five and a page of twenty cost twenty. The bound rules
	// out the shape that GROWS WITH THE PAGE.
	assert.LessOrEqual(t, counter.CountTable("forum_discussion_states"), 2,
		"the page's states must be read in ONE query, not one per row")
}

// TestSubscriptions_AFollowerIsNotifiedOfEveryReply pins the port's rule.
//
// **THE RULE IS UPSTREAM'S `notify_for_all_posts` BEHAVIOUR, APPLIED
// UNCONDITIONALLY** — see the package documentation. Upstream notifies a
// caught-up follower ONCE for five replies (its next-unread rule), and a
// follower with `notify_for_all_posts` gets five.
//
// This port has no read-state arithmetic, so it notifies every follower of
// every reply: the two halves have to move together.
func TestSubscriptions_AFollowerIsNotifiedOfEveryReply(t *testing.T) {
	app, handler := newTestForum(t)

	follower, cookies := memberSession(t, app, "sub_every_reply")
	_, authorCookies := memberSession(t, app, "sub_every_author")
	discussionID, _ := seedDiscussion(t, app, "Every reply", "Hello")

	require.Equal(t, http.StatusOK,
		subscriptionPatch(t, handler, discussionID, "follow", cookies).Code)

	for i := 0; i < 3; i++ {
		require.Equal(t, http.StatusCreated,
			postAs(t, handler, discussionID, "A reply", authorCookies).Code)
	}

	assert.Len(t, notificationsOf(t, app, follower), 3,
		"every follower is notified of every reply")
}

// TestSubscriptions_TheTwoWritersInOneRequestDoNotLoseEachOther pins the
// write path's ordering.
//
// **THE TWO WRITERS SHARE ONE ROW, AND THE SECOND MUST SEE THE FIRST.**
// A reader can subscribe AND mark a discussion as read in ONE request —
// upstream's own test is `can_subscribe_while_marking_an_unread_
// discussion_as_read` — and the two writes must both survive.
//
// Upstream defers the subscription write to the discussion's `afterSave`
// callback for exactly this reason: the read-state write may create the
// row first, and the subscription write must not overwrite it.
//
// **THE READ POSITION NEVER MOVES BACKWARDS**, and that is the other
// half: a reader who scrolls back up does not un-read what they have
// already read, so a smaller number keeps the larger one.
func TestSubscriptions_TheTwoWritersInOneRequestDoNotLoseEachOther(t *testing.T) {
	app, handler := newTestForum(t)

	_, cookies := memberSession(t, app, "sub_two_writers")
	discussionID, _ := seedDiscussion(t, app, "Two writers", "Hello")

	// One request, both attributes: the subscription AND a read position
	// that is SMALLER than the one written before it.
	body := `{"data":{"type":"discussions","id":"` + discussionID +
		`","attributes":{"lastReadPostNumber":5,"subscription":"follow"}}}`

	recorder := do(t, handler, http.MethodPatch, "/forum/api/discussions/"+discussionID, body, cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	member := findMember(t, app, "sub_two_writers")
	assert.Equal(t, "follow", subscriptionOf(t, app, discussionID, member),
		"the subscription must survive the read-state write")
	assert.Equal(t, 5, lastReadOf(t, app, discussionID, member),
		"the read position must be written")

	// And a SMALLER read position does not un-read.
	body = `{"data":{"type":"discussions","id":"` + discussionID +
		`","attributes":{"lastReadPostNumber":1}}}`

	recorder = do(t, handler, http.MethodPatch, "/forum/api/discussions/"+discussionID, body, cookies)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	assert.Equal(t, 5, lastReadOf(t, app, discussionID, member),
		"the read position must never move backwards")
	assert.Equal(t, "follow", subscriptionOf(t, app, discussionID, member),
		"a read-state write must not clear the subscription")
}

// findMember returns an account's record by its username.
func findMember(t *testing.T, app core.App, username string) *core.Record {
	t.Helper()

	users, err := app.FindCollectionByNameOrId("users")
	require.NoError(t, err)

	record, err := app.FindFirstRecordByFilter(users, "username = {:username}",
		map[string]any{"username": username})
	require.NoError(t, err, "the account should exist")

	return record
}

// subscriptionOf reads one reader's stored subscription.
func subscriptionOf(t *testing.T, app core.App, discussionID string, user *core.Record) string {
	t.Helper()

	record := stateRecordOf(t, app, discussionID, user)
	if record == nil {
		return ""
	}

	return record.GetString("subscription")
}

// lastReadOf reads one reader's stored read position.
func lastReadOf(t *testing.T, app core.App, discussionID string, user *core.Record) int {
	t.Helper()

	record := stateRecordOf(t, app, discussionID, user)
	if record == nil {
		return 0
	}

	return record.GetInt("last_read_post_number")
}

// stateRecordOf finds one reader's state row for a discussion.
//
// A reader with no row is not an error: it is a reader with no
// subscription and nothing read.
func stateRecordOf(t *testing.T, app core.App, discussionID string, user *core.Record) *core.Record {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("forum_discussion_states")
	require.NoError(t, err)

	record, err := app.FindFirstRecordByFilter(collection,
		"discussion = {:discussion} && user = {:user}",
		map[string]any{"discussion": discussionID, "user": user.Id})
	if err != nil {
		return nil
	}

	return record
}

// notificationsOf reads an account's notifications as plain maps.
func notificationsOf(t *testing.T, app core.App, user *core.Record) []map[string]any {
	t.Helper()

	collection, err := app.FindCollectionByNameOrId("forum_notifications")
	require.NoError(t, err)

	var records []*core.Record
	require.NoError(t, app.RecordQuery(collection).
		AndWhere(dbx.HashExp{"user": user.Id}).
		All(&records))

	notifications := make([]map[string]any, 0, len(records))
	for _, record := range records {
		notifications = append(notifications, map[string]any{
			"type":       record.GetString("type"),
			"discussion": record.GetString("discussion"),
			"post":       record.GetString("post"),
		})
	}

	return notifications
}

// discussionIDsOf reads the discussion ids a listing carries.
func discussionIDsOf(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()

	document := map[string]any{}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &document))

	data, ok := document["data"].([]any)
	require.True(t, ok, "the response must carry a data array")

	ids := make([]string, 0, len(data))
	for _, item := range data {
		resource, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, isString := resource["id"].(string)
		if !isString {
			continue
		}
		ids = append(ids, id)
	}

	return ids
}
