package api

import (
	"strings"

	"github.com/incurl/riff/pb/flarum/domain"
)

// The prefetch stage of the `included` walk.
//
// The walk resolves a relation by naming ONE related id and asking the
// repository for that one row. A page of twenty posts therefore named twenty
// posts, twenty accounts and twenty discussions, and every one of them was a
// separate query — plus the account's own three rows (the shared `users`
// record, the forum's `forum_user_profiles` row and the `forum_group_users`
// memberships), so a page of twenty posts by twenty authors cost well over a
// hundred queries.
//
// The measurement is in `pb/flarum/included_batching_test.go`: before this
// stage, a page of FIVE discussions read the posts table EIGHTY times and the
// discussions table FORTY-TWO times.
//
// The fix is the one the rest of the codebase already uses: read the whole
// set at once. The identifiers the primaries name are collected BEFORE the
// walk runs, the rows are read in one query per table, and the walk then
// resolves from what was read.
//
// **THE PREFETCH IS AN OPTIMISATION, NEVER A SOURCE OF TRUTH.** A relation
// that was not prefetched is still resolved by the walk, one id at a time, so
// a chain the prefetch did not reach costs what it cost before — never more,
// and never a wrong answer.

// prefetch loads the rows the primaries' FIRST HOP names.
//
// The first hop is the one every primary shares: the discussion's `user` and
// `firstPost`, the post's `user` and `discussion`. The deeper hops are
// resolved from the resources the first hop produced, so they cannot be
// known before the walk runs — and they are covered by the walk's own
// cache, so a relation named by many primaries is still read once.
//
// The rows are read for the ids the primaries name, and only those: a
// prefetch that read the whole table would be worse than the walk it
// replaces.
func (w *includeWalk) prefetch(primaries []Resource, paths []includePath) error {
	if len(primaries) == 0 {
		return nil
	}

	// The ids each table has to be read for.
	var (
		userIDs        []string
		postIDs        []string
		discussionIDs  []string
		groupIDs       []string
		haveUserIDs    bool
		havePostIDs    bool
		haveDiscussIDs bool
		haveGroupIDs   bool
	)

	for _, primary := range primaries {
		for _, path := range paths {
			relation := path.first()
			for _, identifier := range relatedIdentifiers(primary, relation) {
				if identifier.ID == "" {
					continue
				}

				relatedType := identifier.Type
				if relatedType == "" {
					relatedType = primary.Type
				}

				switch relatedType {
				case TypeUser:
					userIDs = append(userIDs, identifier.ID)
					haveUserIDs = true
				case TypePost:
					postIDs = append(postIDs, identifier.ID)
					havePostIDs = true
				case TypeDiscussion:
					discussionIDs = append(discussionIDs, identifier.ID)
					haveDiscussIDs = true
				case TypeGroup:
					groupIDs = append(groupIDs, identifier.ID)
					haveGroupIDs = true
				default:
					// A PLUGIN's own resource type: the plugin's
					// serializer renders it, and the plugin owns
					// how it is read.
				}
			}
		}
	}

	// The ACCOUNTS are read first, because a post's author and a
	// discussion's author are the accounts the primaries name — and an
	// account is three rows.
	if haveUserIDs {
		users, err := w.server.repo.UsersByIDs(userIDs)
		if err != nil {
			return err
		}
		for id, user := range users {
			w.users[id] = user
		}
	}

	if havePostIDs {
		posts, err := w.server.repo.PostsByIDsMap(postIDs)
		if err != nil {
			return err
		}
		for id, post := range posts {
			w.posts[id] = post
		}
	}

	if haveDiscussIDs {
		discussions, err := w.server.repo.DiscussionsByIDs(discussionIDs)
		if err != nil {
			return err
		}
		for id, discussion := range discussions {
			w.discussions[id] = discussion
		}
	}

	if haveGroupIDs {
		groups, err := w.server.repo.GroupsByIDs(groupIDs)
		if err != nil {
			return err
		}
		for id, group := range groups {
			w.groups[id] = group
		}
	}

	// **THE SECOND HOP IS PREFETCHED TOO.** The first hop names posts
	// (a discussion's `firstPost`), and a post names its OWN author — so
	// the accounts the walk is about to ask for are known once the posts
	// are read. Without this the walk resolved every post's author one at
	// a time, and an account is three rows: the `users` record, the
	// forum's profile row and the group memberships.
	//
	// The same holds for the groups: a user resource carries its `groups`
	// relationship, and the group RESOURCES are what the frontend draws a
	// badge from.
	secondHopUserIDs := make([]string, 0, len(w.posts)+len(w.discussions))
	for _, post := range w.posts {
		if post.UserID != "" {
			secondHopUserIDs = append(secondHopUserIDs, post.UserID)
		}
	}
	for _, discussion := range w.discussions {
		if discussion.UserID != "" {
			secondHopUserIDs = append(secondHopUserIDs, discussion.UserID)
		}
	}

	if len(secondHopUserIDs) > 0 {
		users, err := w.server.repo.UsersByIDs(secondHopUserIDs)
		if err != nil {
			return err
		}
		for id, user := range users {
			if _, known := w.users[id]; !known {
				w.users[id] = user
			}
		}
	}

	// The groups the accounts name.
	groupIDs = groupIDsOfAccounts(w.users)
	if len(groupIDs) > 0 {
		groups, err := w.server.repo.GroupsByIDs(groupIDs)
		if err != nil {
			return err
		}
		for id, group := range groups {
			if _, known := w.groups[id]; !known {
				w.groups[id] = group
			}
		}
	}

	return nil
}

// groupIDsOfAccounts returns the group ids the given accounts belong to.
//
// The forum's user resource carries its own `groups` RELATIONSHIP, and the
// group RESOURCES are what the frontend needs to render a badge — so the
// walk follows the `groups` relation of every account it renders.
func groupIDsOfAccounts(users map[string]*domain.User) []string {
	var ids []string
	for _, user := range users {
		for _, groupID := range user.Groups {
			if strings.TrimSpace(groupID) != "" {
				ids = append(ids, groupID)
			}
		}
	}
	return ids
}
