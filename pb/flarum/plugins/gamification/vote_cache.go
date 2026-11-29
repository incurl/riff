package gamification

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/plugin"
)

// voteStateFor returns the post's vote state, computing it at most once per
// request.
//
// The three attributes a post carries (`votes`, `hasUpvoted`,
// `hasDownvoted`) are ONE question asked three times: the tally is the sum
// of the post's votes, and the reader's vote is the one row that is theirs.
//
// The shared read is memoized in the REQUEST context (see
// `plugin.RequestCache`), so a listing of twenty posts costs twenty reads of
// the vote table instead of sixty.
//
// The reader is part of the cache key: the same post has a different state
// for a different reader, and a key without it would serve one reader's
// answer to another.
func voteStateFor(ctx context.Context, app core.App, physical, postID, actorID string) (voteState, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"gamification.voteState:"+voteStateKey(postID, actorID),
		func() (any, error) {
			return postVoteState(app, physical, postID, actorID)
		},
	)
	if err != nil {
		return voteState{}, err
	}

	state, ok := value.(voteState)
	if !ok {
		// A cache that held something else is a bug, not a state to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return postVoteState(app, physical, postID, actorID)
	}

	return state, nil
}

// userScoreFor returns the points an account has earned, computing it at
// most once per request.
//
// The score is rendered for every user on a page, and it is the same number
// under two names (`votes` and `points`), so without the memoization the
// score was computed twice per user \u2014 and each computation reads the
// account's posts and the votes on them.
func userScoreFor(ctx context.Context, app core.App, votesPhysical, postsPhysical, userID string) (int, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"gamification.userScore:"+userID,
		func() (any, error) {
			return userScore(app, votesPhysical, postsPhysical, userID)
		},
	)
	if err != nil {
		return 0, err
	}

	score, ok := value.(int)
	if !ok {
		// A cache that held something else is a bug, not a score to guess
		// at: recomputing is cheaper than serving a wrong one.
		return userScore(app, votesPhysical, postsPhysical, userID)
	}

	return score, nil
}

// userRankFor returns the highest rank an account has earned, computing it
// at most once per request.
//
// The rank is a function of the score, so it is memoized beside it.
func userRankFor(ctx context.Context, app core.App, ranksPhysical, votesPhysical, postsPhysical, userID string) (any, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"gamification.userRank:"+userID,
		func() (any, error) {
			// The rank is a function of the SCORE, and the score is
			// already memoized — so the rank reads the cached score
			// rather than computing it a second time.
			score, err := userScoreFor(ctx, app, votesPhysical, postsPhysical, userID)
			if err != nil {
				return nil, err
			}
			return rankForScore(app, ranksPhysical, score)
		},
	)
	if err != nil {
		return nil, err
	}

	return value, nil
}
