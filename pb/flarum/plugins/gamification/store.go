package gamification

import (
	"context"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/plugin"
)

// The vote values, as upstream's `Vote` model uses them.
const (
	// VoteUp is an upvote.
	VoteUp = 1
	// VoteDown is a downvote.
	VoteDown = -1
)

// postScore returns the sum of a post's votes.
//
// A post with no votes scores zero, which is what the frontend shows.
//
// The rows are filtered by the post in the QUERY: the score is asked for
// once per post on a page (and once more per discussion in a list), so
// summing every vote in the forum for each of them would make a listing
// cost the whole vote table per row.
func postScore(app core.App, physical, postID string) (int, error) {
	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return 0, errors.Wrapf(err, "gamification: the %q collection is missing", physical)
	}

	records, err := app.FindRecordsByFilter(collection, "post = {:post}", "", 0, 0, map[string]any{"post": postID})
	if err != nil {
		return 0, errors.Wrap(err, "gamification: the votes could not be read")
	}

	score := 0
	for _, record := range records {
		score += record.GetInt("value")
	}

	return score, nil
}

// voteState is a post's tally AND the reader's own vote on it.
//
// The three attributes a post carries (`votes`, `hasUpvoted`,
// `hasDownvoted`) are ONE question asked three times: the tally is the sum
// of the rows, and the reader's vote is the one row that is theirs. Reading
// the rows once answers all three, where reading them per attribute asked
// the table three times for every post on the page.
type voteState struct {
	// score is the sum of the post's votes.
	score int
	// up is true when the reader's own vote is an upvote.
	up bool
	// down is true when the reader's own vote is a downvote.
	down bool
	// upvoters and downvoters are the accounts that voted, in the
	// `created_at` order.
	//
	// The voters are carried here because they are the SAME rows as the
	// tally: the `upvotes` and the `downvotes` relationships and the three
	// attributes are one read of the post's votes, not four.
	upvoters   []plugin.Identifier
	downvoters []plugin.Identifier
}

// voteStateKey identifies a post's vote state for one reader.
//
// The reader is part of the key because the reader's own vote is part of the
// answer: the same post has a different state for a different reader.
func voteStateKey(postID, actorID string) string {
	return postID + "|" + actorID
}

// postVoteState reads a post's tally and the reader's own vote in ONE query.
//
// The rows are the same rows in all three cases: the tally sums them, and
// the reader's vote is the one whose `user` column is the reader's.
//
// A caller with no session has no vote, which is false rather than an
// error: the attributes are rendered on every post, including for a guest.
func postVoteState(app core.App, physical, postID, actorID string) (voteState, error) {
	state := voteState{}

	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return state, errors.Wrapf(err, "gamification: the %q collection is missing", physical)
	}

	// The `created_at` order is the order the voters are listed in, so the
	// one read answers both the tally and the two voter lists.
	records, err := app.FindRecordsByFilter(collection, "post = {:post}", "created_at", 0, 0, map[string]any{"post": postID})
	if err != nil {
		return state, errors.Wrap(err, "gamification: the votes could not be read")
	}

	for _, record := range records {
		value := record.GetInt("value")
		state.score += value

		identifier := plugin.Identifier{Type: "users", ID: record.GetString("user")}

		switch value {
		case VoteUp:
			state.upvoters = append(state.upvoters, identifier)
		case VoteDown:
			state.downvoters = append(state.downvoters, identifier)
		default:
			// A vote with any other value counts towards the tally and
			// belongs to neither list.
		}

		if actorID == "" || record.GetString("user") != actorID {
			continue
		}

		switch value {
		case VoteUp:
			state.up = true
		case VoteDown:
			state.down = true
		default:
			// Neither an upvote nor a downvote.
		}
	}

	return state, nil
}

// userScore returns the points an account has earned.
//
// It is the sum of the votes RECEIVED on the account's posts, which is
// upstream's `Vote::updateUserVotes`: a post's author is scored by the
// votes that post attracts, not by the votes they cast.
func userScore(app core.App, votesPhysical, postsPhysical, userID string) (int, error) {
	collection, err := app.FindCollectionByNameOrId(votesPhysical)
	if err != nil {
		return 0, errors.Wrapf(err, "gamification: the %q collection is missing", votesPhysical)
	}

	posts, err := postsByAuthor(app, postsPhysical, userID)
	if err != nil {
		return 0, err
	}

	// The votes on the account's OWN posts, and ONLY those.
	//
	// The old code read the WHOLE vote table and filtered the rows in Go:
	// `FindAllRecords(collection, nil)`. On a forum with a few thousand
	// votes that is a few thousand rows read to sum one account's score,
	// and the user resource is rendered for EVERY user on a page — so a
	// listing of twenty members read the whole vote table twenty times.
	//
	// The rows are narrowed by the post ids instead, which is the same
	// question asked of the database rather than of the result set.
	postIDs := make([]string, 0, len(posts))
	for id := range posts {
		postIDs = append(postIDs, id)
	}
	if len(postIDs) == 0 {
		return 0, nil
	}

	// The predicate is built with dbx, because PocketBase's filter grammar
	// has NO `in` operator — it knows `=`, `!=`, `~`, `!~`, `<`, `<=`, `>` and
	// `>=`, and nothing else. A filter string of `post IN (...)` is a
	// parse error, which is why the filter is not the surface here.
	placeholders := make([]string, 0, len(postIDs))
	params := dbx.Params{}
	for i, id := range postIDs {
		key := "p" + strconv.Itoa(i)
		placeholders = append(placeholders, "{:"+key+"}")
		params[key] = id
	}

	var records []*core.Record
	err = app.RecordQuery(collection).
		AndWhere(dbx.NewExp("post IN ("+strings.Join(placeholders, ",")+")", params)).
		All(&records)
	if err != nil {
		return 0, errors.Wrap(err, "gamification: the votes could not be read")
	}

	score := 0
	for _, record := range records {
		score += record.GetInt("value")
	}

	return score, nil
}

// userRank returns the name of the HIGHEST rank an account has earned.
//
// Upstream attaches EVERY rank whose threshold the account has passed
// (`Rank::where('points', '<=', $user->votes)`) and its frontend renders
// them all as a stack of badges. There is no stored "current rank", so it
// is derived here: the rank with the largest `points` the account
// qualifies for.
//
// The HIGHEST one is the singular answer. A lowest-first reading would
// report "Rookie" for an account that has passed "Veteran", which is the
// opposite of what the badge is for.
// rankForScore returns the name of the highest rank a score has earned.
//
// It is the half of `userRank` that does not need the score, so the caller
// can supply a score it already has — the cached one — rather than
// computing it again.
func rankForScore(app core.App, ranksPhysical string, score int) (string, error) {
	collection, err := app.FindCollectionByNameOrId(ranksPhysical)
	if err != nil {
		return "", errors.Wrapf(err, "gamification: the %q collection is missing", ranksPhysical)
	}

	records, err := app.FindAllRecords(collection, nil)
	if err != nil {
		return "", errors.Wrap(err, "gamification: the ranks could not be read")
	}

	name := ""
	best := -1

	for _, record := range records {
		points := record.GetInt("points")

		// A rank the account has not reached does not count, and a rank
		// with FEWER points than the best one found does not either.
		if points > score || points < best {
			continue
		}

		// Equal points: the first by name wins, so the answer is stable
		// whatever order the records come back in.
		if points == best && name != "" && record.GetString("name") >= name {
			continue
		}

		best = points
		name = record.GetString("name")
	}

	return name, nil
}

// rankIDs returns the ranks an account has earned.
func rankIDs(app core.App, ranksPhysical, votesPhysical, postsPhysical, userID string) ([]plugin.Identifier, error) {
	collection, err := app.FindCollectionByNameOrId(ranksPhysical)
	if err != nil {
		return nil, errors.Wrapf(err, "gamification: the %q collection is missing", ranksPhysical)
	}

	score, err := userScore(app, votesPhysical, postsPhysical, userID)
	if err != nil {
		return nil, err
	}

	records, err := app.FindAllRecords(collection, nil)
	if err != nil {
		return nil, errors.Wrap(err, "gamification: the ranks could not be read")
	}

	ids := make([]plugin.Identifier, 0)
	for _, record := range records {
		if record.GetInt("points") > score {
			continue
		}
		ids = append(ids, plugin.Identifier{Type: TypeRank, ID: record.Id})
	}

	return ids, nil
}

// setVote records (or changes) a vote.
//
// It returns the vote's new value and whether a row was created, so the
// caller can tell a first vote from a change.
//
// The unique index on (post, user) is what makes this safe: a concurrent
// second vote for the same pair cannot add a second row.
func setVote(app core.App, physical, postID, userID string, value int) (int, bool, error) {
	collection, err := app.FindCollectionByNameOrId(physical)
	if err != nil {
		return 0, false, errors.Wrapf(err, "gamification: the %q collection is missing", physical)
	}

	record, err := app.FindFirstRecordByFilter(collection, "post = {:post} && user = {:user}", map[string]any{
		"post": postID,
		"user": userID,
	})

	created := false
	if err != nil {
		record = core.NewRecord(collection)
		record.Set("post", postID)
		record.Set("user", userID)
		created = true
	}

	record.Set("value", value)

	if err := app.Save(record); err != nil {
		return 0, false, errors.Wrap(err, "gamification: the vote could not be saved")
	}

	return record.GetInt("value"), created, nil
}

// postsByAuthor returns the ids of the posts an account wrote.
//
// The collection is the PLUGIN's resolved one, not the literal
// `forum_posts`: an instance with a different forum prefix would otherwise
// read a collection that does not exist, take the fallback below, and
// score every account at zero — silently.
func postsByAuthor(app core.App, postsPhysical, userID string) (map[string]struct{}, error) {
	collection, err := app.FindCollectionByNameOrId(postsPhysical)
	if err != nil {
		return map[string]struct{}{}, nil //nolint:nilerr // a missing collection scores zero
	}

	records, err := app.FindRecordsByFilter(collection, "user = {:user}", "", 0, 0, map[string]any{"user": userID})
	if err != nil {
		return nil, errors.Wrap(err, "gamification: the posts could not be read")
	}

	ids := make(map[string]struct{}, len(records))
	for _, record := range records {
		ids[record.Id] = struct{}{}
	}

	return ids, nil
}

// discussionOfPost returns the discussion a post belongs to.
func discussionOfPost(app core.App, postsPhysical, postID string) (string, error) {
	collection, err := app.FindCollectionByNameOrId(postsPhysical)
	if err != nil {
		return "", errors.Wrapf(err, "gamification: the %q collection is missing", postsPhysical)
	}

	record, err := app.FindRecordById(collection, postID)
	if err != nil {
		return "", err
	}

	return record.GetString("discussion"), nil
}

// firstPostOfDiscussion returns a discussion's first post id.
//
// It is the `first_post` column the post-creation path stamps, which is
// what upstream's `$discussion->first_post_id` is.
//
// The read is MEMOIZED in the request context: the discussion's vote
// attributes are computed for EVERY discussion on a page, and each one
// asked this question — so the discussion row was read once per attribute
// rather than once per discussion.
func firstPostOfDiscussion(ctx context.Context, app core.App, discussionsPhysical, discussionID string) (string, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"gamification.firstPost:"+discussionsPhysical+":"+discussionID,
		func() (any, error) {
			return readFirstPostOfDiscussion(app, discussionsPhysical, discussionID)
		},
	)
	if err != nil {
		return "", err
	}

	postID, ok := value.(string)
	if !ok {
		// A cache that held something else is a bug, not an id to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return readFirstPostOfDiscussion(app, discussionsPhysical, discussionID)
	}

	return postID, nil
}

// readFirstPostOfDiscussion reads the first post id off the discussion row.
func readFirstPostOfDiscussion(app core.App, discussionsPhysical, discussionID string) (string, error) {
	collection, err := app.FindCollectionByNameOrId(discussionsPhysical)
	if err != nil {
		return "", errors.Wrapf(err, "gamification: the %q collection is missing", discussionsPhysical)
	}

	record, err := app.FindRecordById(collection, discussionID)
	if err != nil {
		return "", err
	}

	return record.GetString("first_post"), nil
}

// postAuthor returns the id of the account that wrote a post.
//
// The read is MEMOIZED in the request context: the self-vote rule is asked
// for EVERY post on a page, and each ask read the post row — so a listing
// read the posts table once per post per attribute.
func postAuthor(ctx context.Context, app core.App, postsPhysical, postID string) (string, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"gamification.postAuthor:"+postsPhysical+":"+postID,
		func() (any, error) {
			return readPostAuthor(app, postsPhysical, postID)
		},
	)
	if err != nil {
		return "", err
	}

	author, ok := value.(string)
	if !ok {
		// A cache that held something else is a bug, not an id to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return readPostAuthor(app, postsPhysical, postID)
	}

	return author, nil
}

// readPostAuthor reads the author off the post row.
func readPostAuthor(app core.App, postsPhysical, postID string) (string, error) {
	collection, err := app.FindCollectionByNameOrId(postsPhysical)
	if err != nil {
		return "", errors.Wrapf(err, "gamification: the %q collection is missing", postsPhysical)
	}

	record, err := app.FindRecordById(collection, postID)
	if err != nil {
		return "", err
	}

	return record.GetString("user"), nil
}
