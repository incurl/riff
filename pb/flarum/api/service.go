package api

import (
	"context"
	"log/slog"
	"regexp"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/session"
)

// sessionCSRF verifies a mutating request's CSRF token.
//
// A failed check is a refusal, not a crash: the error is returned and
// the handler turns it into a 403.
func sessionCSRF(e *core.RequestEvent) error {
	return session.VerifyCSRF(e)
}

// slugPattern matches the characters a slug may contain.
var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

// slugify turns a title into a URL slug.
//
// The slug is the discussion's stable, URL-safe name; the id stays the
// identity.
func slugify(title string) string {
	slug := slugPattern.ReplaceAllString(strings.ToLower(title), "-")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		return "discussion"
	}
	if len(slug) > 100 {
		slug = slug[:100]
		slug = strings.Trim(slug, "-")
	}
	return slug
}

// DiscussionSlug builds the slug the API publishes for a discussion.
//
// It is upstream's format: the id, then the title's slug
// (`IdWithTransliteratedSlugDriver::toSlug` is
// `$instance->id . (trim($instance->slug) ? '-' . $instance->slug : ”)`).
//
// **THE ID IS PART OF THE SLUG, and that is what makes it unique.** The
// title's slug alone is not: two discussions may share a title, and
// upstream's slug column is not unique either. Upstream resolves the
// ambiguity by LEADING with the id and reading it back by taking the
// part before the first dash (`fromSlug` splits on `-` and uses the
// first segment).
//
// The frontend builds the discussion URL from this attribute
// (`app.routes.discussion` uses `discussion.slug()`), so publishing
// anything else makes the URL unresolvable: the request comes back as
// `GET /api/discussions/<slug>?bySlug=true`, and the server has to be
// able to find the discussion from it.
func DiscussionSlug(id, titleSlug string) string {
	if titleSlug == "" {
		return id
	}
	return id + "-" + titleSlug
}

// DiscussionIDFromSlug reads the id out of a discussion slug.
//
// It is the inverse of [DiscussionSlug] and mirrors upstream's
// `fromSlug`: the id is the part BEFORE the first dash.
//
// A slug with no dash is taken to be a bare id, so a client that asks
// for a discussion by its id still works.
func DiscussionIDFromSlug(slug string) string {
	if slug == "" {
		return ""
	}
	if index := strings.Index(slug, "-"); index > 0 {
		return slug[:index]
	}
	return slug
}

// createDiscussion creates a discussion and its first post.
//
// The two are written together: a discussion without a first post would
// be invisible in the frontend, which renders the first post inline.
//
// `attributes` is the request's `data.attributes`, and it travels for the
// plugins' sake: the composer carries a poll there (`attributes.poll`),
// and the contributor that stores it runs inside the same transaction —
// so a poll that cannot be written takes the discussion with it.
func (s *Server) createDiscussion(ctx context.Context, e *core.RequestEvent, userID, title, content string, attributes map[string]any, can func(action, subjectType, subjectID string) bool) (*domain.Discussion, *domain.Post, error) {
	contentHTML := s.renderContent(content)

	afterCreate := func(txApp core.App, discussionID, postID string) error {
		return s.contributePost(ctx, e, txApp, userID, discussionID, postID, attributes, can)
	}

	discussionID, postID, err := s.repo.CreateDiscussionWithPost(userID, title, slugify(title), content, contentHTML, afterCreate)
	if err != nil {
		return nil, nil, err
	}

	s.logger.Info("forum: discussion created",
		slog.String("discussion", discussionID),
		slog.String("actor", userID),
	)

	s.dispatch(ctx, "forum.discussion.created", userID, discussionID, map[string]any{"title": title})
	s.dispatch(ctx, "forum.post.created", userID, postID, map[string]any{"discussion": discussionID})

	discussion, err := s.repo.FindDiscussion(discussionID)
	if err != nil {
		return nil, nil, err
	}
	post, err := s.repo.FindPost(postID)
	if err != nil {
		return nil, nil, err
	}
	return discussion, post, nil
}

// createPost adds a reply to a discussion.
//
// The discussion's counters and its last-post pointer are updated in the
// same transaction, so a reader never sees a discussion whose last post
// is missing.
//
// `attributes` is the request's `data.attributes`: the composer's poll
// rides there, and the plugin that stores it runs inside the transaction.
func (s *Server) createPost(ctx context.Context, e *core.RequestEvent, userID, discussionID, content string, attributes map[string]any, can func(action, subjectType, subjectID string) bool) (*domain.Post, error) {
	contentHTML := s.renderContent(content)

	afterCreate := func(txApp core.App, createdDiscussionID, postID string) error {
		return s.contributePost(ctx, e, txApp, userID, createdDiscussionID, postID, attributes, can)
	}

	postID, err := s.repo.CreatePost(userID, discussionID, content, contentHTML, afterCreate)
	if err != nil {
		return nil, err
	}

	s.logger.Info("forum: post created",
		slog.String("post", postID),
		slog.String("discussion", discussionID),
		slog.String("actor", userID),
	)

	s.dispatch(ctx, "forum.post.created", userID, postID, map[string]any{"discussion": discussionID})

	post, err := s.repo.FindPost(postID)
	if err != nil {
		return nil, err
	}
	return post, nil
}

// renderContent renders a post's Markdown source into the HTML the
// frontend displays.
//
// The frontend inserts `contentHtml` as trusted HTML, so the forum
// renders it server-side rather than letting the browser do it. A
// failure to render is not fatal: the source is served as-is, which is
// what a client without a renderer would show.
func (s *Server) renderContent(content string) string {
	if s.renderer == nil {
		return content
	}
	rendered, err := s.renderer.RenderHTML([]byte(content))
	if err != nil {
		s.logger.Error("forum: the post content could not be rendered",
			slog.String("error", err.Error()),
		)
		return content
	}
	return rendered
}

// dispatch fires an after-event.
//
// The bus is optional: the API server works without one, which is what
// the unit tests use.
func (s *Server) dispatch(ctx context.Context, name, actor, target string, data map[string]any) {
	if s.bus == nil {
		return
	}
	s.bus.DispatchAfter(ctx, flarumcore.Event{
		Name:   name,
		Actor:  actor,
		Target: target,
		Data:   data,
	})
}
