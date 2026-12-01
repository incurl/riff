package api

import (
	"context"
	"sync"
)

// The discussion's own relations: its posts and its tags.
//
// A discussion resource carries both as RELATIONSHIPS, so rendering one
// reads the discussion's post ids and its tag ids. Read one discussion at a
// time, that is two queries per discussion — and a listing of twenty
// discussions spent forty of them on rows the page already knew the ids of.
//
// The reads are therefore BATCHED: the first discussion that asks for its
// relations asks for the WHOLE PAGE's, and the rest read from the answer.
//
// The batch is scoped to the request, so it cannot serve one page's
// discussions to another.

// discussionRelationsKey is the context key the batched relations live under.
type discussionRelationsKey struct{}

// discussionRelations holds the batched post and tag ids.
type discussionRelations struct {
	mu      sync.Mutex
	postIDs map[string][]string
	tagIDs  map[string][]string
}

// withDiscussionRelations returns a context carrying the batched relations.
//
// The batch is filled on the first ask: the ids of the discussions that need
// them are known to the caller that renders the page, and they are handed to
// [Server.primeDiscussionRelations].
func withDiscussionRelations(ctx context.Context) context.Context {
	relations := &discussionRelations{
		postIDs: map[string][]string{},
		tagIDs:  map[string][]string{},
	}
	ctx = context.WithValue(ctx, discussionRelationsKey{}, relations)

	return ctx
}

// discussionRelationsFrom returns the batched relations the context carries.
func discussionRelationsFrom(ctx context.Context) *discussionRelations {
	if ctx == nil {
		return nil
	}
	relations, ok := ctx.Value(discussionRelationsKey{}).(*discussionRelations)
	if !ok {
		return nil
	}
	return relations
}

// primeDiscussionRelations reads the post and tag ids of the given
// discussions in ONE query each.
//
// It is called once per page — by the handler that knows which discussions
// the page holds — so the relations are read for the whole page rather than
// one discussion at a time.
func (s *Server) primeDiscussionRelations(ctx context.Context, discussionIDs []string) {
	relations := discussionRelationsFrom(ctx)
	if relations == nil || len(discussionIDs) == 0 {
		return
	}

	postIDs, err := s.repo.DiscussionPostIDsMap(discussionIDs)
	if err != nil {
		return
	}
	tagIDs, err := s.repo.DiscussionTagIDsMap(discussionIDs)
	if err != nil {
		return
	}

	relations.mu.Lock()
	defer relations.mu.Unlock()
	for id, ids := range postIDs {
		relations.postIDs[id] = ids
	}
	for id, ids := range tagIDs {
		relations.tagIDs[id] = ids
	}
}

// discussionPostIDs returns the post ids of a discussion.
//
// It reads the batched answer when there is one, and falls through to the
// repository otherwise — so a path that renders a single discussion (the
// show endpoint) still works, and it costs what it cost before.
func (s *Server) discussionPostIDs(ctx context.Context, discussionID string) ([]string, error) {
	if relations := discussionRelationsFrom(ctx); relations != nil {
		relations.mu.Lock()
		ids, ok := relations.postIDs[discussionID]
		relations.mu.Unlock()
		if ok {
			return ids, nil
		}
	}

	return s.repo.DiscussionPostIDs(discussionID)
}

// discussionTagIDs returns the tag ids of a discussion.
//
// It reads the batched answer when there is one, and falls through to the
// repository otherwise.
func (s *Server) discussionTagIDs(ctx context.Context, discussionID string) ([]string, error) {
	if relations := discussionRelationsFrom(ctx); relations != nil {
		relations.mu.Lock()
		ids, ok := relations.tagIDs[discussionID]
		relations.mu.Unlock()
		if ok {
			return ids, nil
		}
	}

	return s.repo.DiscussionTagIDs(discussionID)
}
