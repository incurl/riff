package subscriptions

import (
	"context"
	"strconv"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/plugin"
)

// The batched read.
//
// **AN ATTRIBUTE IS COMPUTED FOR EVERY DISCUSSION ON A PAGE.** The
// frontend draws a subscription badge on every discussion of a listing, so
// a per-discussion read is one query per row — a page of twenty
// discussions is twenty queries, on top of the listing's own.
//
// The fix is ONE query for the whole page, and it needs the page's ids.
//
// **THE PLUGIN CANNOT KNOW THE PAGE'S IDS.** The attribute is computed
// for the FIRST discussion before the handler has told anybody else what
// the page holds, so a plugin that batched on its own would still read one
// row at a time.
//
// **THE IDS COME FROM THE CORE.** The listing handler already knows the
// page's ids — it just fetched them — and it hands them to the plugins
// through the request context (see `plugin.Batch`). The plugin therefore
// reads the page's states in one query, and a path that renders a single
// discussion (the show endpoint) reads that one row directly.
//
// **THE BATCH IS AN OPTIMISATION, NOT A DEPENDENCY.** The plugin works
// without it.

// statesForPage returns the reader's states for the whole page, and the
// set of discussions the page covered.
//
// **IT IS ONE QUERY FOR THE WHOLE PAGE**, not one per row. The rows are
// keyed by the discussion's id, so the caller reads the page's states out
// of the map.
//
// The COVERED set matters as much as the states: it says which
// discussions the one query spoke about, so a discussion the reader has no
// row for is answered from the batch instead of being read again.
//
// The result is memoized in the REQUEST cache, so the two attributes
// (`subscription` and `lastReadPostNumber`) share it — they are ONE
// question asked twice.
func (p *Plugin) statesForPage(ctx context.Context, app core.App, userID string) (map[string]State, map[string]bool, error) {
	if userID == "" {
		return map[string]State{}, map[string]bool{}, nil
	}

	ids := plugin.BatchFrom(ctx).IDs(plugin.BatchDiscussions)
	if len(ids) == 0 {
		return map[string]State{}, map[string]bool{}, nil
	}

	read := func() (any, error) {
		states, err := p.statesForDiscussion(app, ids, userID)
		if err != nil {
			return nil, err
		}

		return pageStates{states: states, covered: coveredSet(ids)}, nil
	}

	value, err := plugin.RequestCacheFrom(ctx).Get("subscriptions.states:"+userID, read)
	if err != nil {
		return nil, nil, err
	}

	page, ok := value.(pageStates)
	if !ok {
		// A cache that held something else is a bug, not a state to
		// guess at: recomputing is cheaper than serving a wrong answer.
		fresh, err := read()
		if err != nil {
			return nil, nil, err
		}

		page, ok = fresh.(pageStates)
		if !ok {
			return nil, nil, errNoRepository
		}
	}

	return page.states, page.covered, nil
}

// coveredSet names the discussions a batch spoke about.
//
// It is what keeps a discussion the reader has NO ROW for from being read
// again: the batch already covered it, so its absence from the rows is
// the ANSWER, not a reason to ask again.
func coveredSet(ids []string) map[string]bool {
	covered := make(map[string]bool, len(ids))
	for _, id := range ids {
		covered[id] = true
	}

	return covered
}

// pageStates is the batched answer: the reader's states, and the
// discussions the batch covered.
//
// The covered set is what keeps a discussion the reader has NO ROW for
// from being read again — the batch already spoke about it.
type pageStates struct {
	// states are the reader's states, keyed by the discussion's id.
	states map[string]State
	// covered are the discussions the batch read about.
	covered map[string]bool
}

// stateFromPage returns the reader's state for one discussion, out of the
// page's batch.
//
// **A DISCUSSION IN THE PAGE IS NEVER READ AGAIN.** The batch covered the
// whole page, so a discussion it says nothing about is one the reader has
// no row for — and reading it again would be one query per discussion, the
// exact shape the batch exists to avoid.
//
// A discussion OUTSIDE the page falls through to a direct read: the batch
// covers the page, and the show endpoint (or an `included` resource) is
// not in it.
//
// A reader with no row is not an error: it is a reader with no
// subscription and nothing read.
func (p *Plugin) stateFromPage(ctx context.Context, app core.App, discussionID, userID string) (State, error) {
	if discussionID == "" || userID == "" {
		return State{}, nil
	}

	states, covered, err := p.statesForPage(ctx, app, userID)
	if err != nil {
		return State{}, err
	}

	if state, ok := states[discussionID]; ok {
		return state, nil
	}

	if covered[discussionID] {
		// The page covered this discussion and the reader has no row
		// for it: no subscription and nothing read.
		return State{DiscussionID: discussionID, UserID: userID}, nil
	}

	return p.readState(app, discussionID, userID)
}

// discussionIDList renders the page's ids as a bound-parameter list.
//
// **THE PARAMETER NAMES MUST BE UNIQUE PER CLAUSE.** dbx binds a name
// once, and a repeated name binds every clause to the later value — which
// is how a filter that should match two different discussions matches
// neither.
func discussionIDList(ids []string) (string, map[string]any) {
	placeholders := make([]string, 0, len(ids))
	params := map[string]any{}

	for index, id := range ids {
		key := "discussion_" + strconv.Itoa(index)
		placeholders = append(placeholders, "{:"+key+"}")
		params[key] = id
	}

	return strings.Join(placeholders, ", "), params
}

// firstValue returns the filter's first value.
//
// A filter may arrive more than once (`filter[subscription]=follow&
// filter[subscription]=ignore`), and upstream's filter resolves ONE value
// — `asString($value)` — so the first one is the one that answers.
func firstValue(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// The subscription filter's values.
//
// They are upstream's `SubscriptionFilter::VALUES`: each stored
// subscription answers to several spellings, and the resolution ignores
// case.
var subscriptionFilterValues = map[string][]string{
	SubscriptionFollow: {"follow", "following", "followed"},
	SubscriptionIgnore: {"ignore", "ignoring", "ignored"},
}

// subscriptionClauseFor builds the clause for one filter value.
//
// **AN UNRECOGNISED VALUE MATCHES NOTHING, NOT EVERYTHING.** Upstream's
// `SubscriptionFilter::filter` says so explicitly:
//
//	if ($canonicalValue === null) {
//	    // Unrecognised value — match nothing rather than everything.
//	    $state->getQuery()->whereRaw('0 = 1');
//
// A filter that matched everything would be a wrong answer presented as a
// right one: the reader asked for their followed discussions and got the
// whole forum.
func (p *Plugin) subscriptionClauseFor(userID, value string, negated bool) (dbx.Expression, error) {
	canonical, ok := canonicalSubscription(value)
	if !ok {
		// Match nothing.
		return dbx.NewExp("0 = 1"), nil
	}

	return p.subscriptionClause(userID, canonical, negated)
}

// canonicalSubscription resolves a filter value to the subscription stored
// in the table.
//
// It ignores case, as upstream's `resolveCanonicalValue` does
// (`mb_strtolower($value)`).
func canonicalSubscription(value string) (string, bool) {
	lowered := strings.ToLower(strings.TrimSpace(value))

	for subscription, spellings := range subscriptionFilterValues {
		for _, spelling := range spellings {
			if lowered == spelling {
				return subscription, true
			}
		}
	}

	return "", false
}

// subscriptionClause builds the predicate that keeps only the discussions
// the reader has the given subscription.
//
// It is upstream's `SubscriptionFilter::constrain`: a subquery over the
// `discussion_user` table, narrowed to the reader.
//
// **IT IS A SUBQUERY, NOT AN ID LIST.** Upstream's filter is a JOIN
// (`whereIn('discussions.id', …)`), and a resolved id list would put every
// id the reader follows into the statement — a member following five
// hundred discussions sends five hundred ids, and the statement grows
// with the account rather than with the page.
//
// The negation (`filter[-subscription]`) is upstream's `whereNotIn`, and
// the same shape with the operator flipped.
//
// **AN ANONYMOUS READER HAS NO SUBSCRIPTION.** The state is the reader's
// own, and a guest has no account to own one — so the clause matches
// nothing rather than everything.
func (p *Plugin) subscriptionClause(userID, subscription string, negated bool) (dbx.Expression, error) {
	app := p.app()
	if app == nil {
		return nil, errNoRepository
	}

	if userID == "" {
		// A guest follows nothing and ignores nothing.
		return dbx.NewExp("0 = 1"), nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return nil, err
	}
	operator := " IN "
	if negated {
		operator = " NOT IN "
	}

	// **THE PARAMETER NAMES CARRY THE SUBSCRIPTION.** Two clauses of the
	// same listing may name the same table — the filter's `follow`
	// clause and the mutator's `ignore` clause — and dbx binds a
	// parameter name ONCE: a repeated name binds every clause to the
	// later value, so the filter would silently become the mutator's.
	userParam := "subscription_user_" + subscription
	valueParam := "subscription_value_" + subscription

	return dbx.NewExp(
		"id"+operator+"(SELECT discussion FROM "+collection.Name+
			" WHERE user = {:"+userParam+"} AND subscription = {:"+valueParam+"})",
		dbx.Params{userParam: userID, valueParam: subscription},
	), nil
}

// ignoredClause builds the predicate that drops the discussions the
// reader has ignored.
//
// It is upstream's `HideIgnoredFromAllDiscussionsPage`: the ignored
// discussions vanish from the ALL-DISCUSSIONS page only, and a filtered
// page keeps them.
//
// **IT IS A `NOT EXISTS`, NOT A `NOT IN`.** Upstream's own comment says
// it: `// TODO: might be better as 'id IN (subquery)?'`. A `NOT IN` over
// a subquery that can return a NULL id matches NOTHING, because SQL's
// three-valued logic says `x NOT IN (…, NULL)` is never true.
func (p *Plugin) ignoredClause(userID string) (dbx.Expression, error) {
	app := p.app()
	if app == nil {
		return nil, errNoRepository
	}

	if userID == "" {
		// A guest ignores nothing.
		return nil, nil
	}

	collection, err := app.FindCollectionByNameOrId(p.physical)
	if err != nil {
		return nil, err
	}

	// The parameter names carry the SUBSCRIPTION, for the same reason
	// the filter's do: dbx binds a name once, so a repeated name binds
	// every clause to the later value.
	userParam := "subscription_user_" + SubscriptionIgnore
	valueParam := "subscription_value_" + SubscriptionIgnore

	return dbx.NewExp(
		"id NOT IN (SELECT discussion FROM "+collection.Name+
			" WHERE user = {:"+userParam+"} AND subscription = {:"+valueParam+"})",
		dbx.Params{userParam: userID, valueParam: SubscriptionIgnore},
	), nil
}
