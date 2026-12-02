package subscriptions

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The plugin's pure half: the filter's value resolution and the read
// position's reader.
//
// They are tested here rather than through the HTTP surface because each
// one has a rule a route test would only reach by accident — the
// unrecognised value that must match NOTHING rather than everything, and
// the number that must never move backwards.

// TestCanonicalSubscription_ResolvesEveryUpstreamSpelling pins the
// filter's values.
//
// **THE SPELLINGS ARE UPSTREAM'S.** Upstream's
// `SubscriptionFilter::VALUES` accepts three spellings for each stored
// subscription — `follow`/`following`/`followed` and
// `ignore`/`ignoring`/`ignored` — and the frontend's gambit sends the
// `following` and `ignoring` forms.
func TestCanonicalSubscription_ResolvesEveryUpstreamSpelling(t *testing.T) {
	for _, spelling := range []string{"follow", "following", "followed"} {
		canonical, ok := canonicalSubscription(spelling)
		assert.True(t, ok, "%q must resolve", spelling)
		assert.Equal(t, SubscriptionFollow, canonical, "%q must resolve to follow", spelling)
	}

	for _, spelling := range []string{"ignore", "ignoring", "ignored"} {
		canonical, ok := canonicalSubscription(spelling)
		assert.True(t, ok, "%q must resolve", spelling)
		assert.Equal(t, SubscriptionIgnore, canonical, "%q must resolve to ignore", spelling)
	}
}

// TestCanonicalSubscription_IgnoresCase pins upstream's resolution.
//
// Upstream lowercases the value before it looks it up
// (`mb_strtolower($value)`), so `Follow` resolves too.
func TestCanonicalSubscription_IgnoresCase(t *testing.T) {
	canonical, ok := canonicalSubscription("FOLLOW")
	assert.True(t, ok)
	assert.Equal(t, SubscriptionFollow, canonical)

	canonical, ok = canonicalSubscription("  Following  ")
	assert.True(t, ok)
	assert.Equal(t, SubscriptionFollow, canonical)
}

// TestCanonicalSubscription_RejectsAnUnknownValue pins upstream's rule.
//
// **AN UNRECOGNISED VALUE MATCHES NOTHING, NOT EVERYTHING.** Upstream's
// `SubscriptionFilter::filter` says so explicitly:
//
//	if ($canonicalValue === null) {
//	    // Unrecognised value — match nothing rather than everything.
//
// A filter that matched everything would be a wrong answer presented as a
// right one: the reader asked for their followed discussions and got the
// whole forum.
func TestCanonicalSubscription_RejectsAnUnknownValue(t *testing.T) {
	for _, value := range []string{"", "  ", "bogus", "unfollow", "not_following"} {
		_, ok := canonicalSubscription(value)
		assert.False(t, ok, "%q must not resolve", value)
	}
}

// TestAttributeNumber_ReadsEveryShapeTheClientSends pins the read
// position's reader.
//
// The client sent JSON, so the number arrives as a `float64` — and a
// client that sent it as a string (a hand-written API call) sends a
// `string`. **AN ATTRIBUTE THE SERVER REFUSES TO READ IS A CONTROL THAT
// CHANGES NOTHING**, so every shape the client can send is accepted.
func TestAttributeNumber_ReadsEveryShapeTheClientSends(t *testing.T) {
	for _, value := range []any{float64(3), 3, int64(3), "3"} {
		number, ok := attributeNumber(value)
		assert.True(t, ok, "%v must be read", value)
		assert.Equal(t, 3, number, "%v must read as three", value)
	}
}

// TestAttributeNumber_RejectsWhatIsNotANumber pins the reader's other
// half.
//
// A `nil` is an EXPLICIT null — the client sent it — and it is not a
// number. A boolean is not a number either, and a string that is not a
// number is a client's mistake rather than a position.
func TestAttributeNumber_RejectsWhatIsNotANumber(t *testing.T) {
	for _, value := range []any{nil, true, "three", "", []any{1}} {
		_, ok := attributeNumber(value)
		assert.False(t, ok, "%v must not be read as a number", value)
	}
}

// TestFirstValue_TakesTheFirstValue pins the filter's value choice.
//
// A filter may arrive more than once (`filter[subscription]=follow&
// filter[subscription]=ignore`), and upstream's filter resolves ONE value
// — `asString($value)` — so the first one is the one that answers.
func TestFirstValue_TakesTheFirstValue(t *testing.T) {
	assert.Equal(t, "follow", firstValue([]string{"follow", "ignore"}))
	assert.Equal(t, "", firstValue(nil))
	assert.Equal(t, "", firstValue([]string{}))
}

// TestState_FollowsAndIgnores pins the state's own predicates.
//
// They are the reader's answer about a discussion, and the two are
// exclusive: a discussion is followed or ignored, never both.
func TestState_FollowsAndIgnores(t *testing.T) {
	assert.True(t, State{Subscription: SubscriptionFollow}.Follows())
	assert.False(t, State{Subscription: SubscriptionFollow}.Ignores())

	assert.True(t, State{Subscription: SubscriptionIgnore}.Ignores())
	assert.False(t, State{Subscription: SubscriptionIgnore}.Follows())

	// A reader with NO subscription is neither.
	empty := State{}
	assert.False(t, empty.Follows())
	assert.False(t, empty.Ignores())
}
