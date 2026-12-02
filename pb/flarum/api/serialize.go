package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"time"

	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/session"
)

// Resource type names.
//
// These are the JSON:API types the reused frontend expects; the models
// in the frontend's `common/models` directory are keyed by them.
const (
	// TypeForum is the forum resource.
	TypeForum = "forums"
	// TypeUser is the user resource.
	TypeUser = "users"
	// TypeGroup is the group resource.
	TypeGroup = "groups"
	// TypeDiscussion is the discussion resource.
	TypeDiscussion = "discussions"
	// TypePost is the post resource.
	TypePost = "posts"
	// TypeNotification is the notification resource.
	TypeNotification = "notifications"
	// TypeTag is the tag resource.
	TypeTag = "tags"
	// TypePoll is the poll resource.
	//
	// It is upstream's `polls`, which the polls extension registers.
	TypePoll = "polls"
	// TypePollOption is the poll option resource.
	//
	// It is upstream's `poll_options`.
	TypePollOption = "poll_options"
	// TypePollVote is the poll vote resource.
	//
	// It is upstream's `poll_votes`.
	TypePollVote = "poll_votes"
)

// DefaultForumTitle is the title the forum shows until an administrator
// sets one.
//
// The admin's Basics page writes the `forum_title` setting; the forum
// document serves it as `title`, the boot shell renders it as the
// `<title>` and the header link, and the admin payload shows it in the
// form. This constant is only the FALLBACK, but it has to be ONE value:
// the shell is rendered on the server before the app boots, so a shell
// that fell back to a different default than the document would show one
// name for a frame and another afterwards.
const DefaultForumTitle = "Forum"

// timestamp renders a time as the RFC 3339 string JSON:API expects.
//
// The frontend's Model.transformDate parses it with new Date(), so the
// string must be a valid RFC 3339 timestamp. A zero time renders as an
// empty string, which the frontend reads as "no date".
// timestamp renders an instant for the wire, or NULL when there is none.
//
// **AN ABSENT DATE IS `null`, NOT `""`.** The frontend transforms the value
// with `Model.transformDate`, which is `value != null ? new Date(value) :
// value` — so `""` becomes `new Date("")`, an INVALID DATE OBJECT, which is
// truthy. Every derived flag on the model then reads backwards: `isHidden()`
// is `!!hiddenAt`, so EVERY post and discussion reported itself as hidden, the
// hide control never rendered (the delete/restore branch took over), and every
// content extension gated on `!post.isHidden()` — the poll, the markdown
// enhancements — silently drew nothing. `null` short-circuits the transform
// and the flag is false.
func timestamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}

	return t.UTC().Format(time.RFC3339)
}

// UserResource renders a user as a JSON:API resource.
//
// The attribute names match the frontend's User model exactly: the
// frontend reads `username`, `displayName`, `avatarUrl`, `groups` and the
// `can*` flags by name.
//
// It is exported so the module can put the caller into the boot
// payload: the frontend reads the user from the store, and a
// relationship's identifier alone carries no attributes.
func (s *Server) UserResource(user *domain.User) Resource {
	return s.userResourceView(context.Background(), "", false, user, user.Groups)
}

// UserResourceFor renders an account as the CALLER sees it.
//
// `actorID` is what makes the owner-scoped attributes appear — `email`, and the
// notification preferences — so the boot payload's own resource uses this rather
// than [Server.UserResource], which passes no actor and therefore renders the
// generic view.
func (s *Server) UserResourceFor(actorID string, user *domain.User) Resource {
	return s.userResourceView(context.Background(), actorID, false, user, user.Groups)
}

// UserResourceForCaller renders an account with the CALLER's own powers.
//
// It is [Server.UserResourceFor] plus the caller's ADMIN flag, which the
// plugin attributes need: `canEditNickname` (the Nicknames extension) answers
// "may THIS caller rename THIS account", and an administrator renaming
// somebody else is exactly the case it exists for. The flag is a parameter
// rather than a lookup because the caller is already resolved on every path
// that has one — looking it up again would be a query per row of a listing.
func (s *Server) UserResourceForCaller(caller session.Actor, user *domain.User) Resource {
	return s.userResourceAsCaller(context.Background(), caller, user)
}

// userResourceAsCaller is [Server.UserResourceForCaller] carrying the
// REQUEST's context, which a plugin attribute may need.
func (s *Server) userResourceAsCaller(ctx context.Context, caller session.Actor, user *domain.User) Resource {
	return s.userResourceView(ctx, caller.ID(), caller.IsAdmin(), user, user.Groups)
}

// avatarURL is the public URL of an account's picture, or empty.
//
// The bytes come from PocketBase's `users.avatar` file, streamed through
// this module's own `{basePath}/avatars/{id}` route (see the module's
// avatar handler) rather than linked at PocketBase's native
// `/api/files/users/...` URL: that one lives at the root of the
// listener, which the forum does not own. The route answers 404 when
// there is no picture, which is what makes the frontend render initials.
func (s *Server) avatarURL(user *domain.User) string {
	if user == nil || user.AvatarURL == "" {
		return ""
	}

	// **THE URL CARRIES THE FILE'S NAME.** `avatar.go` serves a `?v=` request
	// as immutable and an unversioned one as `no-cache`, and PocketBase names
	// a stored file uniquely on every save — so the name IS the digest. Without
	// it, an upload changes the bytes under a URL that never changes, and a
	// browser (or the CDN in front of the forum) keeps showing the previous
	// picture.
	return s.basePath + "/avatars/" + user.ID + "?v=" + url.QueryEscape(user.AvatarURL)
}

// applyPluginAttributes fills in the attributes the plugins contributed
// for a resource type.
//
// It is the one place a plugin's contribution reaches the wire, so every
// resource type plugins extend goes through it. A type that did not would
// carry its plugin attributes nowhere, and the frontend would read them as
// undefined — a missing `canLock` silently hides the lock control.
func (s *Server) applyPluginAttributes(ctx context.Context, resource *Resource, actorID, recordID string, isAdmin bool) error {
	for _, source := range s.attributes[resource.Type] {
		req := AttributeRequest{
			ActorID:  actorID,
			RecordID: recordID,
			Type:     resource.Type,
			IsAdmin:  isAdmin,
		}

		// An invisible field is ABSENT, not null — upstream's serializer
		// does not emit it at all.
		if source.Visible != nil && !source.Visible(ctx, req) {
			continue
		}

		value, err := source.Value(ctx, req)
		if err != nil {
			return err
		}
		if resource.Attributes == nil {
			resource.Attributes = map[string]any{}
		}
		resource.Attributes[source.Name] = value
	}
	return nil
}

// userResource renders a user resource, knowing whether the CALLER is an
// administrator.
//
// `callerIsAdmin` is what the CALLER may do, not what the account IS: the
// `canEdit*` flags below are questions about the pair, and a plugin attribute
// that gates on `IsAdmin` (the Nicknames extension's `canEditNickname`) reads
// it too.
func (s *Server) userResourceView(ctx context.Context, actorID string, callerIsAdmin bool, user *domain.User, groups []string) Resource {
	if groups == nil {
		groups = user.Groups
	}

	// The preferences are the account's OWN, and nobody else's: upstream
	// makes the field visible only to the caller
	// (`UserResource` → `->visible(fn ($user, $context) => $context->getActor()->id === $user->id)`),
	// and the settings page is the only reader.
	//
	// They carry the forum's notification DEFAULTS merged under the stored
	// ones: the settings page renders a checkbox per preference key and
	// disables the ones the map does not name, so an account that never
	// touched a preference would otherwise see a grid of dead controls.
	preferences := map[string]any{}
	if actorID != "" && actorID == user.ID {
		preferences = s.repo.NotificationPreferences(user.ID)
	}

	// **THE EDIT FLAGS ARE THE CALLER'S POWERS, AND THEY MUST AGREE WITH THE
	// ENDPOINTS.** Upstream's `UserResource` asks `$actor->can('edit', $user)`,
	// `can('editGroups', $user)` and `can('editAvatar', $user)`; this port has
	// none of the `user.edit*` permissions, so each flag is the question its
	// handler actually asks:
	//
	//   - `updateUserHandler` lets the account ITSELF and an administrator
	//     write the profile (that is where `preferences` and the Nicknames
	//     extension's `nickname` are stored);
	//   - `setUserGroups` demands an administrator, because the membership is
	//     what makes an account a moderator;
	//   - `uploadAvatarHandler` / `deleteAvatarHandler` admit the account
	//     itself and an administrator, for the same reason the profile write
	//     does.
	//
	// The flags were hardcoded FALSE, so `UserControls` never drew the pencil
	// on a profile page and `UserPage` never drew the avatar editor — and the
	// Nicknames extension's nickname field lives in the modal that pencil
	// opens, so a nickname could not be changed from a profile at all.
	//
	// `canEditCredentials` stays false: the username, the email and the
	// password belong to the HOST's auth layer (`shared-users.md`), the update
	// handler ignores them, and the EditUserModal gates those fields on this
	// flag — a field whose save does nothing is a control the forum cannot
	// honour. `canDelete` stays false for the same reason: the port has no
	// account-deletion route.
	isSelf := actorID != "" && actorID == user.ID

	attributes := map[string]any{
		"username":                user.Username,
		"displayName":             user.DisplayName,
		"slug":                    user.Username,
		"avatarUrl":               s.avatarURL(user),
		"hasUploadedAvatar":       user.AvatarURL != "",
		"isAdmin":                 user.IsAdmin,
		"joinTime":                timestamp(user.JoinedAt),
		"lastSeenAt":              timestamp(user.LastSeenAt),
		"discussionCount":         user.DiscussionCount,
		"commentCount":            user.CommentCount,
		"unreadNotificationCount": user.UnreadNotificationCount,
		"newNotificationCount":    user.UnreadNotificationCount,
		"preferences":             preferences,
		"canEdit":                 isSelf || callerIsAdmin,
		"canEditAvatar":           isSelf || callerIsAdmin,
		"canEditGroups":           callerIsAdmin,
		"canEditCredentials":      false,
		"canDelete":               false,
	}

	// THE ACCOUNT'S OWN ADDRESS, AND ONLY EVER ITS OWN.
	//
	// Upstream's `UserResource` makes `email` visible to the actor for their own
	// record (`->visible(fn ($user, $context) => $context->getActor()->id ===
	// $user->id)`), and the admin Mail page's “this will send an email to …” line
	// is its reader: without it that sentence said “undefined”. Every OTHER
	// account's resource omits it — the same serializer renders post authors,
	// mentions and the user list, so an unconditional attribute would hand every
	// reader every member's address (see `domain.User.Email` and
	// `docs/design/flarum/shared-users.md`).
	if actorID != "" && actorID == user.ID && user.Email != "" {
		attributes["email"] = user.Email
	}

	relationships := map[string]Relationship{
		"groups": {Data: identifiers(TypeGroup, groups)},
	}

	resource := Resource{
		Type:          TypeUser,
		ID:            user.ID,
		Attributes:    attributes,
		Relationships: relationships,
	}

	// A plugin attribute that gates on `IsAdmin` is answered for the REAL
	// caller now: the Nicknames extension's `canEditNickname` is "may this
	// caller rename this account", and an administrator renaming somebody
	// else is the case it exists for. Everything else on this path (the
	// suspension attributes) asks the permission checker, which already
	// knows the caller.
	if err := s.applyPluginAttributes(ctx, &resource, actorID, user.ID, callerIsAdmin); err != nil {
		s.logger.Debug("forum: a user attribute could not be computed", slog.String("error", err.Error()))
	}

	// A plugin's relation on a USER is the same story: `user.ranks()` is
	// resolved out of the store, which is filled from `included`, so a
	// relation the serializer never emitted is a badge that never draws.
	//
	// A failure is logged rather than fatal, for the same reason the
	// attributes are: this resource is rendered inside list responses.
	if err := s.applyPluginRelationships(ctx, &resource, actorID, user.ID); err != nil {
		s.logger.Debug("forum: a user relationship could not be computed", slog.String("error", err.Error()))
	}

	return resource
}

// groupResource renders a group as a JSON:API resource.
func groupResource(group *domain.Group) Resource {
	return Resource{
		Type: TypeGroup,
		ID:   group.ID,
		Attributes: map[string]any{
			"nameSingular": group.NameSingular,
			"namePlural":   group.NamePlural,
			"color":        group.Color,
			"icon":         group.Icon,
			"isHidden":     group.IsHidden,
			"position":     group.Position,
			"memberCount":  group.MemberCount,
		},
	}
}

// discussionResource renders a discussion as a JSON:API resource.
//
// The `can*` attributes carry the caller's own capabilities, which is
// how the frontend decides whether to show the edit/hide/delete
// controls.
func discussionResource(discussion *domain.Discussion, canReply, canRename, canHide, canDelete, canTag bool, tagIDs []string) Resource {
	attributes := map[string]any{
		"title":            discussion.Title,
		"slug":             DiscussionSlug(discussion.ID, discussion.Slug),
		"createdAt":        timestamp(discussion.CreatedAt),
		"lastPostedAt":     timestamp(discussion.LastPostedAt),
		"lastPostNumber":   discussion.LastPostNumber,
		"commentCount":     discussion.CommentCount,
		"participantCount": discussion.ParticipantCount,
		"viewCount":        discussion.ViewCount,
		"isHidden":         discussion.IsHidden,
		"hiddenAt":         timestamp(discussion.HiddenAt),
		"canReply":         canReply,
		"canRename":        canRename,
		"canHide":          canHide,
		"canDelete":        canDelete,
		// Upstream's tags extension exposes the same flag
		// (`Schema\Boolean::make('canTag')`), computed with the same
		// policy the tag endpoint checks, so the control and the
		// endpoint always agree.
		"canTag":      canTag,
		"unreadCount": 0,
	}

	relationships := map[string]Relationship{
		"user":           {Data: identifier(TypeUser, discussion.UserID)},
		"lastPostedUser": {Data: identifier(TypeUser, discussion.LastPostedUserID)},
		"firstPost":      {Data: identifier(TypePost, discussion.FirstPostID)},
		"lastPost":       {Data: identifier(TypePost, discussion.LastPostID)},
		"hiddenUser":     {Data: identifier(TypeUser, discussion.HiddenUserID)},
		"posts":          {Data: identifiers(TypePost, discussion.PostIDs)},
		"tags":           {Data: identifiers(TypeTag, tagIDs)},
	}

	return Resource{
		Type:          TypeDiscussion,
		ID:            discussion.ID,
		Attributes:    attributes,
		Relationships: relationships,
	}
}

// postResource renders a post as a JSON:API resource.
//
// The `contentHtml` attribute is what the frontend renders; `content`
// carries the Markdown source for the edit form.
//
// **`contentType` IS THE POST'S KIND, NOT THE SOURCE'S MEDIA TYPE.** Upstream's
// `PostSerializer` sets it to `$post->type` (`comment`,
// `discussionRenamed`, …), and the frontend uses it as a KEY:
//
//	app.postComponents[post.contentType()]   // PostType.tsx
//	post.contentType() === 'comment'         // PostControls, likes, PostPreview
//
// This port published the SOURCE FORMAT there (`text/html`), which is what
// `posts.content_type` holds — so `app.postComponents['text/html']` was
// undefined and `PostType` rendered NOTHING: the discussion page showed an
// empty article for every post, with the avatar and the header and no body.
// It also silently disabled everything gated on the same string — the like
// button, the poll, the edit/hide/delete controls, the last-post excerpt in
// the discussion list, and the `discussionRenamed` event post.
//
// The source format is still on the wire, under its own name: it is a fact
// about the stored row, not the post's kind, and the frontend has no reader
// for it — it exists so a client that wants it does not have to guess.
func postResource(post *domain.Post, canEdit, canDelete, canHide bool, extra map[string]any) Resource {
	attributes := map[string]any{
		"content":      postContent(post),
		"contentHtml":  post.ContentHTML,
		"contentType":  post.Type,
		"sourceFormat": post.ContentType,
		"createdAt":    timestamp(post.CreatedAt),
		"editedAt":     timestamp(post.EditedAt),
		"hiddenAt":     timestamp(post.HiddenAt),
		"isHidden":     post.IsHidden,
		"number":       post.Number,
		"type":         post.Type,
		"canEdit":      canEdit,
		"canDelete":    canDelete,
		"canHide":      canHide,
		"renderFailed": false,
	}

	// A plugin's contributed attributes ride alongside the core ones.
	for key, value := range extra {
		attributes[key] = value
	}

	relationships := map[string]Relationship{
		"user":       {Data: identifier(TypeUser, post.UserID)},
		"discussion": {Data: identifier(TypeDiscussion, post.DiscussionID)},
		"editedUser": {Data: identifier(TypeUser, post.EditedUserID)},
		"hiddenUser": {Data: identifier(TypeUser, post.HiddenUserID)},
	}

	return Resource{
		Type:          TypePost,
		ID:            post.ID,
		Attributes:    attributes,
		Relationships: relationships,
	}
}

// postContent returns a post's content in the shape its type expects.
//
// An EVENT post (a rename, a tag change) stores its data as a JSON ARRAY —
// upstream's `DiscussionTaggedPost::buildContent` returns
// `[oldTagIds, newTagIds]` — and the frontend reads it as an array:
// `post.content()[0]` is the first element, not the first character.
//
// The column is an editor field (text), so the array is stored as its JSON
// text and DECODED back into an array here. A comment's content is prose and
// stays a string.
func postContent(post *domain.Post) any {
	if post.Type != "comment" {
		var decoded []any
		if err := json.Unmarshal([]byte(post.Content), &decoded); err == nil {
			return decoded
		}
	}

	return post.Content
}

// notificationResource renders a notification as a JSON:API resource.
//
// **THE KIND TRAVELS AS `contentType`, NOT `type`.** The vendored SPA
// looks the component up by that name: `NotificationType.tsx` reads
// `notification.contentType()` and uses it as the key into
// `app.notificationComponents`. A notification that carries the kind
// under any other name has an `undefined` contentType, the component
// lookup misses, and the list renders an EMPTY ROW — while the unread
// badge still counts it, because the badge reads `isRead`.
//
// The symptom is a badge with a blank list.
//
// `type` is kept alongside it: the forum's own API and the MCP surface
// read it, and a field that is only renamed is a breaking change for
// whatever consumed the old name.
func notificationResource(notification *domain.Notification) Resource {
	attributes := map[string]any{
		"contentType": notification.Type,
		"content":     notification.Subject,
		"type":        notification.Type,
		"subject":     notification.Subject,
		"excerpt":     notification.Excerpt,
		"readAt":      timestamp(notification.ReadAt),
		"createdAt":   timestamp(notification.CreatedAt),
		"isRead":      notification.IsRead,
	}

	relationships := map[string]Relationship{
		"user":       {Data: identifier(TypeUser, notification.UserID)},
		"fromUser":   {Data: identifier(TypeUser, notification.FromUserID)},
		"discussion": {Data: identifier(TypeDiscussion, notification.DiscussionID)},
		"post":       {Data: identifier(TypePost, notification.PostID)},
	}

	return Resource{
		Type:          TypeNotification,
		ID:            notification.ID,
		Attributes:    attributes,
		Relationships: relationships,
	}
}

// NotificationDocument builds the JSON:API document a notification is
// published as over the realtime channel.
//
// It is the document the frontend's `app.store.pushPayload` consumes: the
// resource under `data`, and the records its relationships point at under
// `included`.
//
// The `included` half is not optional. The frontend resolves a relationship
// through the STORE (`Model.hasOne` is `store.getById(type, id)`), so a
// relationship whose target never arrived reads as ABSENT — and a
// notification whose `fromUser` is missing renders a BLANK ROW in the inbox.
// The upstream generator has the same requirement, and the same reason.
//
// The notification is serialized for its RECIPIENT: the fields it may see
// are the ones it would see by fetching it. The upstream generator makes the
// same request with the recipient as the actor.
//
// The `included` records are the notification's `fromUser` and its recipient.
// The reader needs the author (it is what the inbox row shows) and the
// account itself (the row links to it).
func NotificationDocument(notification *domain.Notification, users []*domain.User) map[string]any {
	if notification == nil {
		return nil
	}

	resource := notificationResource(notification)

	document := map[string]any{
		"data": map[string]any{
			"type":          resource.Type,
			"id":            resource.ID,
			"attributes":    resource.Attributes,
			"relationships": resource.Relationships,
		},
	}

	included := make([]map[string]any, 0, len(users))
	for _, user := range users {
		if user == nil {
			continue
		}
		included = append(included, map[string]any{
			"type":          TypeUser,
			"id":            user.ID,
			"attributes":    userResourceAttributes(user),
			"relationships": map[string]any{},
		})
	}
	if len(included) > 0 {
		document["included"] = included
	}

	return document
}

// userResourceAttributes builds an account's attributes.
//
// It is the half of the user resource that does not depend on the CALLER, so
// the realtime payload can carry an account without asking who is reading.
func userResourceAttributes(user *domain.User) map[string]any {
	return map[string]any{
		"username":          user.Username,
		"displayName":       user.DisplayName,
		"slug":              user.Username,
		"avatarUrl":         "",
		"hasUploadedAvatar": user.AvatarURL != "",
		"isAdmin":           user.IsAdmin,
		"joinTime":          timestamp(user.JoinedAt),
		"lastSeenAt":        timestamp(user.LastSeenAt),
	}
}

// identifier builds a resource identifier.
func identifier(resourceType, id string) any {
	if id == "" {
		return nil
	}
	return Identifier{Type: resourceType, ID: id}
}

// identifiers builds a list of resource identifiers.
func identifiers(resourceType string, ids []string) []Identifier {
	out := make([]Identifier, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		out = append(out, Identifier{Type: resourceType, ID: id})
	}
	return out
}
