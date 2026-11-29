package likes

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/plugin"
)

// likeStateFor returns the post's like state, computing it at most once per
// request.
//
// The two attributes a post carries (`likesCount` and `isLiked`) are ONE
// question asked twice: the count is how many rows there are, and the
// reader's like is the one row that is theirs.
//
// The shared read is memoized in the REQUEST context (see
// `plugin.RequestCache`), so a listing of twenty posts costs twenty reads of
// the like table instead of forty.
//
// The reader is part of the cache key: the same post has a different state
// for a different reader, and a key without it would serve one reader's
// answer to another.
func likeStateFor(ctx context.Context, app core.App, postID, userID string) (likeState, error) {
	value, err := plugin.RequestCacheFrom(ctx).Get(
		"likes.likeState:"+postID+"|"+userID,
		func() (any, error) {
			return postLikeState(app, postID, userID)
		},
	)
	if err != nil {
		return likeState{}, err
	}

	state, ok := value.(likeState)
	if !ok {
		// A cache that held something else is a bug, not a state to guess
		// at: recomputing is cheaper than serving a wrong answer.
		return postLikeState(app, postID, userID)
	}

	return state, nil
}
