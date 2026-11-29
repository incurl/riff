package likes

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
)

// likeCollection returns the plugin's collection.
func likeCollection(app core.App) (*core.Collection, error) {
	collection, err := app.FindCollectionByNameOrId("forum_likes")
	if err != nil {
		return nil, errors.Wrap(err, "likes: the forum_likes collection is missing")
	}
	return collection, nil
}

// likeCount returns how many users liked a post.
func likeCount(app core.App, postID string) (int, error) {
	collection, err := likeCollection(app)
	if err != nil {
		return 0, err
	}
	records, err := app.FindRecordsByFilter(collection, "post = {:post}", "", 0, 0,
		map[string]any{"post": postID})
	if err != nil {
		return 0, err
	}
	return len(records), nil
}

// likeState is a post's like COUNT and whether the reader liked it.
//
// The two attributes a post carries (`likesCount` and `isLiked`) are ONE
// question asked twice: the count is how many rows there are, and the
// reader's like is the one row that is theirs. Reading the rows once
// answers both, where reading them per attribute asked the table twice for
// every post on the page.
type likeState struct {
	// count is how many users liked the post.
	count int
	// liked is true when the reader liked it.
	liked bool
	// likers are the accounts that liked it, the reader's own row FIRST
	// and the rest in `created_at` order.
	//
	// The ORDER is upstream's: its `likes` relationship scope sorts the
	// actor's own row to the front before the date order, and it is what
	// lets the frontend tell which of the listed likers is the reader —
	// without a second lookup.
	likers []string
}

// postLikeState reads a post's like count and the reader's own like in ONE
// query.
//
// The rows are the same rows in both cases: the count is how many there are,
// and the reader's like is the one whose `user` column is the reader's.
//
// A caller with no session has not liked anything, which is false rather
// than an error: the attributes are rendered on every post, including for a
// guest.
func postLikeState(app core.App, postID, userID string) (likeState, error) {
	state := likeState{}

	collection, err := likeCollection(app)
	if err != nil {
		return state, err
	}

	records, err := app.FindRecordsByFilter(collection, "post = {:post}", "created_at", 0, 0,
		map[string]any{"post": postID})
	if err != nil {
		return state, err
	}

	state.count = len(records)

	// The likers, with the reader's own row FIRST.
	actorFirst := ""
	ids := make([]string, 0, len(records))

	for _, record := range records {
		user := record.GetString("user")

		if userID != "" && user == userID {
			state.liked = true
			if actorFirst == "" {
				actorFirst = user
			}
			continue
		}

		ids = append(ids, user)
	}

	if actorFirst != "" {
		ids = append([]string{actorFirst}, ids...)
	}
	state.likers = ids

	return state, nil
}

// addLike likes a post.
//
// It is idempotent: liking a post the user already liked leaves the
// like count unchanged. The unique index is the final guard, so a
// concurrent double-click cannot create a second row.
func addLike(app core.App, postID, userID string) error {
	collection, err := likeCollection(app)
	if err != nil {
		return err
	}
	existing, err := app.FindFirstRecordByFilter(collection, "post = {:post} && user = {:user}",
		map[string]any{"post": postID, "user": userID})
	if err == nil && existing != nil {
		return nil
	}

	record := core.NewRecord(collection)
	record.Set("post", postID)
	record.Set("user", userID)
	return app.Save(record)
}

// removeLike unlikes a post.
//
// It is idempotent too: unliking a post that was never liked succeeds.
func removeLike(app core.App, postID, userID string) error {
	collection, err := likeCollection(app)
	if err != nil {
		return err
	}
	record, err := app.FindFirstRecordByFilter(collection, "post = {:post} && user = {:user}",
		map[string]any{"post": postID, "user": userID})
	if err != nil {
		// The like is already gone: unliking twice is not a failure.
		return nil //nolint:nilerr // an absent like is already unliked
	}
	return app.Delete(record)
}
