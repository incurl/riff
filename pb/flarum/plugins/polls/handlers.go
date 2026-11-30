package polls

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// voteHandler serves PATCH /api/polls/{id}/votes.
//
// The body carries the voter's SELECTION: the set of option ids they
// have chosen. It is the whole selection rather than a delta, so the
// client and the server cannot disagree about what "my vote" is — which
// is upstream's `MultipleVotesPoll`.
//
// The route is registered for PATCH and for POST, because the frontend
// rewrites a PATCH into a POST with the method in a header and
// PocketBase's router matches on the REAL method before any handler
// runs.
func (p *Plugin) voteHandler(e *core.RequestEvent) error {
	// The route answers one verb. A POST that names no override is
	// refused, because a plain POST is not a vote.
	if err := api.RequireMethod(e, http.MethodPatch); err != nil {
		return api.WriteMethodError(e, err)
	}

	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to do that.")
	}
	if err := api.VerifyCSRF(e); err != nil {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "The request could not be verified.")
	}

	pollID := e.Request.PathValue("id")
	if pollID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A poll is required.")
	}

	poll, err := findPoll(e.App, p.physical[pollsCollection], pollID)
	if err != nil {
		return api.WriteError(e, http.StatusNotFound, api.CodeNotFound, "That poll does not exist.")
	}

	// The vote is gated by the plugin's own permission, scoped to the
	// DISCUSSION the poll hangs off.
	//
	// **UPSTREAM SCOPES IT TO THE DISCUSSION, NOT TO THE POLL.** Its
	// policy is `$actor->can('polls.vote', $discussion)`, and this
	// port's key table maps upstream's `discussion.polls.vote` onto
	// `votePoll`. A poll-scoped check can never match a grant the
	// operator made for a discussion — and it is the same scope the
	// `canVote` attribute asks, so the flag and the write path agree.
	subjectType, subjectID, err := p.voteSubject(e.App, poll)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}

	allowed, err := api.Can(e, domain.PermissionVotePoll, subjectType, subjectID)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}
	if !allowed {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "You are not allowed to vote in that poll.")
	}

	// An ended poll takes no votes.
	if poll.hasEnded(nowString()) {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "That poll has ended.")
	}

	optionIDs, err := voteOptionIDs(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "The vote could not be read.")
	}

	options, err := findOptions(e.App, p.physical[optionsCollection], pollID)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}

	// The options must belong to the poll. A vote for an option of
	// another poll would otherwise count towards this one.
	known := make(map[string]struct{}, len(options))
	for _, option := range options {
		known[option.ID] = struct{}{}
	}
	for _, optionID := range optionIDs {
		if _, ok := known[optionID]; !ok {
			return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "Invalid option ID.")
		}
	}

	// The selection may not exceed what the poll allows.
	maxVotes := poll.Settings.maxVotes(len(options))
	if len(optionIDs) > maxVotes {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "You may not pick that many options.")
	}

	// CHANGING a vote is a separate power. Upstream asks for
	// `changeVote` only when the new selection differs from the old
	// one, so a voter who submits the same selection twice is not
	// refused for a vote they did not change.
	if err := p.checkChangeVote(e, poll, optionIDs, actor.User.ID); err != nil {
		return err
	}

	if _, _, err := applyVotes(e.App, p.physical[votesCollection], pollID, actor.User.ID, optionIDs); err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}

	// The counts are RECOMPUTED from the vote rows rather than
	// incremented, so they cannot drift.
	if err := recountOptions(e.App, p.physical[optionsCollection], p.physical[votesCollection], pollID); err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}
	if err := recountPoll(e.App, p.physical[pollsCollection], p.physical[votesCollection], pollID); err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}

	return p.writePoll(e, http.StatusOK, pollID)
}

// checkChangeVote refuses a vote that CHANGES an existing one when the
// caller may not change it.
//
// Upstream's rule: the `changeVote` permission, or the poll's own
// `allow_change_vote` setting. The check only fires when the selection
// actually differs, so re-submitting the same vote is not a change.
func (p *Plugin) checkChangeVote(e *core.RequestEvent, poll *pollRecord, optionIDs []string, userID string) error {
	existing, err := votesByUser(e.App, p.physical[votesCollection], poll.ID, userID)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}
	if len(existing) == 0 {
		// A first vote is not a change.
		return nil
	}

	current := make(map[string]struct{}, len(existing))
	for _, vote := range existing {
		current[vote.GetString("option")] = struct{}{}
	}

	wanted := make(map[string]struct{}, len(optionIDs))
	for _, optionID := range optionIDs {
		wanted[optionID] = struct{}{}
	}

	if len(current) == len(wanted) {
		same := true
		for optionID := range current {
			if _, ok := wanted[optionID]; !ok {
				same = false
				break
			}
		}
		if same {
			// The same selection: not a change.
			return nil
		}
	}

	subjectType, subjectID, err := p.voteSubject(e.App, poll)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}

	allowed, err := api.Can(e, domain.PermissionChangePollVote, subjectType, subjectID)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The vote could not be recorded.")
	}
	if allowed {
		return nil
	}

	if poll.Settings.AllowChangeVote {
		return nil
	}

	return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "You are not allowed to change your vote.")
}

// voteOptionIDs reads the selected option ids from the body.
//
// The body is the JSON:API shape (`{"data":{"optionIds":[...]}}`) and the
// flat form (`{"optionIds":[...]}`), because the upstream frontend posts
// the first and an API consumer the second.
func voteOptionIDs(e *core.RequestEvent) ([]string, error) {
	body := map[string]any{}

	if err := api.DecodeBody(e, &body); err != nil {
		return nil, err
	}

	raw, ok := body["optionIds"]
	if !ok {
		if data, isData := body["data"].(map[string]any); isData {
			raw, ok = data["optionIds"]
		}
	}
	if !ok {
		return nil, nil
	}

	list, ok := raw.([]any)
	if !ok {
		return nil, errBadOptionIDs
	}

	ids := make([]string, 0, len(list))
	for _, item := range list {
		id, ok := item.(string)
		if !ok {
			return nil, errBadOptionIDs
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		ids = append(ids, id)
	}

	return ids, nil
}

// showPollHandler serves GET /api/polls/{id}.
func (p *Plugin) showPollHandler(e *core.RequestEvent) error {
	pollID := e.Request.PathValue("id")
	if pollID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A poll is required.")
	}

	return p.writePoll(e, http.StatusOK, pollID)
}

// listPollsHandler serves GET /api/polls.
//
// The list is the polls of the post the caller names, or every poll
// when no post is named.
func (p *Plugin) listPollsHandler(e *core.RequestEvent) error {
	postID := strings.TrimSpace(e.Request.URL.Query().Get("post"))

	polls, err := p.listPolls(e.App, postID)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The polls could not be loaded.")
	}

	resources := make([]api.Resource, 0, len(polls))
	for _, poll := range polls {
		resource, err := p.pollResource(e, poll)
		if err != nil {
			return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The polls could not be loaded.")
		}
		resources = append(resources, resource)
	}

	return api.WriteDocument(e, http.StatusOK, api.Document{Data: resources})
}

// listPolls returns the polls of a post, or every poll.
func (p *Plugin) listPolls(app core.App, postID string) ([]*pollRecord, error) {
	collection, err := app.FindCollectionByNameOrId(p.physical[pollsCollection])
	if err != nil {
		return nil, errors.Wrapf(err, "polls: the %q collection is missing", p.physical[pollsCollection])
	}

	records, err := app.FindAllRecords(collection, nil)
	if err != nil {
		return nil, err
	}

	polls := make([]*pollRecord, 0)
	for _, record := range records {
		if postID != "" && record.GetString("post") != postID {
			continue
		}
		polls = append(polls, decodePoll(record))
	}

	return polls, nil
}

// createPollHandler serves POST /api/polls.
//
// It is upstream's `CreatePollController`: a poll is created against a POST
// (`data.relationships.post`), with its question, its options and its
// settings, and the caller must be allowed to start a poll there —
// upstream's `PostPolicy::startPoll`, which is `polls.start` scoped to the
// discussion AND the right to edit the post.
//
// **THE POLL AND ITS OPTIONS ARE ONE TRANSACTION.** A poll with no options
// is a poll nobody can answer: the option rows are part of what the poll IS,
// not a follow-up, so a partial write would leave a question on screen with
// nothing to pick.
//
// The answer is the poll RESOURCE with its options and the caller's own
// votes, the same document `writePoll` produces — so the frontend can push
// it into the store and render it without a refetch.
func (p *Plugin) createPollHandler(e *core.RequestEvent) error {
	actor, err := api.RequireAuth(e)
	if err != nil {
		return api.WriteError(e, http.StatusUnauthorized, api.CodeNotAuthenticated, "You must be signed in to do that.")
	}
	if err := api.VerifyCSRF(e); err != nil {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "The request could not be verified.")
	}

	body := map[string]any{}
	if err := api.DecodeBody(e, &body); err != nil {
		return api.WriteError(e, http.StatusBadRequest, api.CodeValidationFailed, "The request body could not be read.")
	}

	attributes, relationships := jsonAPIEnvelope(body)

	postID := relationshipID(relationships, "post")
	if postID == "" {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, "A poll must belong to a post.")
	}

	discussionID, err := p.discussionOfPost(e.App, postID)
	if err != nil || discussionID == "" {
		return api.WriteError(e, http.StatusNotFound, api.CodeNotFound, "That post does not exist.")
	}

	// Upstream's `PostPolicy::startPoll`: may start polls in the
	// discussion, and may edit the post — so a member may add a poll to
	// their own post, and nothing else.
	allowed, err := api.Can(e, domain.PermissionStartPoll, api.TypeDiscussion, discussionID)
	if err != nil || !allowed {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "You are not allowed to start a poll here.")
	}
	// **MAY EDIT THE POST** is the core's OWNERSHIP-aware question, not the
	// moderator grant: `PermissionEditPost` is the group row that lets a
	// moderator edit anybody's post, and asking it would refuse the author.
	// Upstream asks `$actor->can('edit', $post)`, which is its `PostPolicy` —
	// the author while the editing window is open, or a moderator. So the
	// check is the same one the edit endpoint uses.
	canEdit, err := api.CanEditPost(e, postID)
	if err != nil || !canEdit {
		return api.WriteError(e, http.StatusForbidden, api.CodePermissionDenied, "You are not allowed to start a poll here.")
	}

	payload, err := parsePollPayload(attributes)
	if err != nil {
		return api.WriteError(e, http.StatusUnprocessableEntity, api.CodeValidationFailed, err.Error())
	}

	pollID, err := createPoll(e.App, p.physical[pollsCollection], p.physical[optionsCollection], pollRecord{
		PostID:   postID,
		UserID:   actor.User.ID,
		Question: payload.Question,
		Settings: payload.Settings,
	}, payload.Options)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The poll could not be created.")
	}

	return p.writePoll(e, http.StatusCreated, pollID)
}

// pollPayload is a parsed poll request: the question, its options and the
// settings, whichever surface sent it.
type pollPayload struct {
	// Question is the poll's question.
	Question string
	// Options are the answers, normalised.
	Options []string
	// Settings are the poll's switches.
	Settings pollSettings
}

// parsePollPayload reads a poll's attributes.
//
// It is shared by the create ROUTE and by the post CONTRIBUTOR, because the
// two must accept the same document: the post control posts it to
// `/api/polls`, and the composer carries the same attributes in
// `data.attributes.poll`. Two parsers would drift, and the drift would show
// as a form one surface accepts and the other refuses.
//
// **THE OPTIONS COME IN TWO SPELLINGS.** Upstream's `CreatePollHandler` reads
// `options: [{answer: "..."}]`; this port's older create body sends
// `answers: ["..."]`. Both are accepted, and both are normalised the same way
// (trimmed, blanks dropped, duplicates dropped).
func parsePollPayload(attributes map[string]any) (pollPayload, error) {
	question := strings.TrimSpace(stringAttribute(attributes, "question"))
	if question == "" {
		return pollPayload{}, api.NewValidationError("A poll needs a question.")
	}

	answers := append(stringListAttribute(attributes, "answers"), stringListAttribute(attributes, "options")...)
	options := normaliseAnswers(answers)
	if len(options) < 2 {
		return pollPayload{}, api.NewValidationError("A poll needs at least two options.")
	}

	// `allowChangeVote` is upstream's attribute and defaults to ON, which is
	// what this port has always done: a poll that cannot change a vote is
	// the exception, and a client that does not name it gets the common case.
	allowChangeVote := true
	if raw, ok := attributes["allowChangeVote"].(bool); ok {
		allowChangeVote = raw
	}

	return pollPayload{
		Question: question,
		Options:  options,
		Settings: pollSettings{
			AllowChangeVote:    allowChangeVote,
			PublicPoll:         boolAttribute(attributes, "publicPoll"),
			AllowMultipleVotes: boolAttribute(attributes, "allowMultipleVotes"),
			MaxVotes:           intAttribute(attributes, "maxVotes"),
			HideVotes:          boolAttribute(attributes, "hideVotes"),
		},
	}, nil
}

// contributePost stores the poll a composer sent with the post.
//
// It is upstream's `SavePollsToDatabase`: the payload rides in
// `attributes.poll` on the post create request, and the poll is written in
// the post's TRANSACTION (`req.App` is the transaction-bound app, so a
// failure rolls the post back). Without it the composer's poll would be a
// payload the server reads nowhere.
//
// **THE PERMISSION IS THE DISCUSSION'S.** Upstream's `PostPolicy::startPoll`
// asks `polls.start` scoped to the discussion for a post that does not exist
// yet, and adds the edit gate only for an existing one. The post here has
// just been written, but it is the post being CREATED in this request, so
// asking the discussion question is the same answer — and the same scope the
// `canStartPoll` flags publish.
func (p *Plugin) contributePost(_ context.Context, req *plugin.PostContribution) error {
	raw, present := req.Attributes["poll"]
	if !present || raw == nil {
		return nil
	}

	attributes, ok := raw.(map[string]any)
	if !ok {
		return api.NewValidationError("The poll could not be read.")
	}

	if req.Can == nil || !req.Can(domain.PermissionStartPoll, api.TypeDiscussion, req.DiscussionID) {
		return api.NewValidationError("You are not allowed to start a poll here.")
	}

	payload, err := parsePollPayload(attributes)
	if err != nil {
		// parsePollPayload already answers with the validation failure the
		// API renders, so it travels unchanged.
		return err
	}

	_, err = createPoll(req.App, p.physical[pollsCollection], p.physical[optionsCollection], pollRecord{
		PostID:   req.PostID,
		UserID:   req.ActorID,
		Question: payload.Question,
		Settings: payload.Settings,
	}, payload.Options)
	if err != nil {
		return errors.Wrap(err, "polls: the poll could not be created")
	}

	return nil
}

// jsonAPIEnvelope splits a JSON:API body into its attributes and its
// relationships.
//
// A body the frontend posts is `{"data":{"attributes":{...},
// "relationships":{...}}}`; a flat body is accepted too, because an upstream
// client and the forum's own front end do not agree on the wrapper.
func jsonAPIEnvelope(body map[string]any) (map[string]any, map[string]any) {
	data, ok := body["data"].(map[string]any)
	if !ok {
		return body, nil
	}

	attributes, hasAttributes := data["attributes"].(map[string]any)
	if !hasAttributes {
		attributes = nil
	}

	relationships, hasRelationships := data["relationships"].(map[string]any)
	if !hasRelationships {
		relationships = nil
	}

	return attributes, relationships
}

// relationshipID reads the id of a to-one relationship.
func relationshipID(relationships map[string]any, name string) string {
	relationship, ok := relationships[name].(map[string]any)
	if !ok {
		return ""
	}

	data, ok := relationship["data"].(map[string]any)
	if !ok {
		return ""
	}

	id, isString := data["id"].(string)
	if !isString {
		return ""
	}

	return id
}

// stringAttribute reads a string attribute.
func stringAttribute(attributes map[string]any, name string) string {
	value, isString := attributes[name].(string)
	if !isString {
		return ""
	}

	return value
}

// boolAttribute reads a boolean attribute.
func boolAttribute(attributes map[string]any, name string) bool {
	value, isBool := attributes[name].(bool)
	if !isBool {
		return false
	}

	return value
}

// intAttribute reads a numeric attribute.
func intAttribute(attributes map[string]any, name string) int {
	if value, ok := attributes[name].(float64); ok {
		return int(value)
	}
	return 0
}

// stringListAttribute reads a list of strings, in either the array form or the
// `[{answer: "..."}]` form an option object carries.
func stringListAttribute(attributes map[string]any, name string) []string {
	values, ok := attributes[name].([]any)
	if !ok {
		return nil
	}

	out := make([]string, 0, len(values))
	for _, value := range values {
		switch typed := value.(type) {
		case string:
			out = append(out, typed)
		case map[string]any:
			if answer, ok := typed["answer"].(string); ok {
				out = append(out, answer)
			}
		default:
			// An option of another shape carries no answer; it is skipped
			// rather than guessed at.
		}
	}

	return out
}

// normaliseAnswers trims the answers, drops the blanks and drops duplicates.
//
// A duplicate option is a poll whose two choices are one choice: a voter
// cannot express a preference between them, and the counts split across rows
// that read the same.
func normaliseAnswers(answers []string) []string {
	seen := make(map[string]struct{}, len(answers))
	options := make([]string, 0, len(answers))

	for _, answer := range answers {
		answer = strings.TrimSpace(answer)
		if answer == "" {
			continue
		}
		key := strings.ToLower(answer)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		options = append(options, answer)
	}

	return options
}

// writePoll answers with the poll's resource and its included options.
//
// **THE INCLUDED SET IS THE POLL'S OPTIONS AND THE CALLER'S OWN VOTES**,
// which is upstream's `['options', 'myVotes', 'myVotes.option']` on the
// poll's own show endpoint.
//
// The frontend reads the reader's current selection out of
// `poll.myVotes()` → `vote.option()`, so a response without the vote
// RESOURCES renders a poll whose ticked box does not match what the
// reader picked.
func (p *Plugin) writePoll(e *core.RequestEvent, status int, pollID string) error {
	poll, err := findPoll(e.App, p.physical[pollsCollection], pollID)
	if err != nil {
		return api.WriteError(e, http.StatusNotFound, api.CodeNotFound, "That poll does not exist.")
	}

	resource, err := p.pollResource(e, poll)
	if err != nil {
		if errors.Is(err, errPollGone) {
			return api.WriteError(e, http.StatusNotFound, api.CodeNotFound, "That poll does not exist.")
		}
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The poll could not be loaded.")
	}

	included, err := p.pollIncluded(e, poll)
	if err != nil {
		return api.WriteError(e, http.StatusInternalServerError, api.CodeInternal, "The poll could not be loaded.")
	}

	return api.WriteDocument(e, status, api.Document{
		Data:     resource,
		Included: included,
	})
}

// pollIncluded builds the `included` array for a poll: its options, the
// caller's own votes, and the option each of those votes names.
//
// It is the same set the forum's `included` walk builds for a poll, so
// the poll fetched by id and the poll that arrived with a post carry
// the same resources.
func (p *Plugin) pollIncluded(e *core.RequestEvent, poll *pollRecord) ([]api.Resource, error) {
	req := p.resourceRequest(e)

	included := make([]api.Resource, 0)

	options, err := findOptions(e.App, p.physical[optionsCollection], poll.ID)
	if err != nil {
		return nil, err
	}

	for _, option := range options {
		rendered, err := p.renderPollOption(e.Request.Context(), &plugin.ResourceRequest{
			App:       req.App,
			ActorID:   req.ActorID,
			ID:        option.ID,
			IsAdmin:   req.IsAdmin,
			Can:       req.Can,
			CanScoped: req.CanScoped,
		})
		if err != nil {
			return nil, err
		}
		if rendered == nil {
			continue
		}
		included = append(included, pluginResourceToAPI(*rendered))
	}

	// The caller's own votes, and the option each names.
	myVotes, err := p.myVoteIdentifiers(e.App, poll.ID, req.ActorID)
	if err != nil {
		return nil, err
	}

	for _, vote := range myVotes {
		rendered, err := p.renderPollVote(e.Request.Context(), &plugin.ResourceRequest{
			App:       req.App,
			ActorID:   req.ActorID,
			ID:        vote.ID,
			IsAdmin:   req.IsAdmin,
			Can:       req.Can,
			CanScoped: req.CanScoped,
		})
		if err != nil {
			return nil, err
		}
		if rendered == nil {
			continue
		}
		included = append(included, pluginResourceToAPI(*rendered))
	}

	return included, nil
}

// pollResource renders a poll as a JSON:API resource.
//
// **IT IS THE SAME BUILDER THE `included` WALK USES.** The plugin's own
// route and the forum's `included` walk must answer with the SAME
// shape, or the frontend sees two different polls: the one it fetched
// by id and the one that arrived with the post.
//
// The resource serializer is the single implementation, and this is the
// plugin-facing form of it.
func (p *Plugin) pollResource(e *core.RequestEvent, poll *pollRecord) (api.Resource, error) {
	req := p.resourceRequest(e)
	req.ID = poll.ID

	rendered, err := p.renderPoll(e.Request.Context(), req)
	if err != nil {
		return api.Resource{}, err
	}
	if rendered == nil {
		return api.Resource{}, errPollGone
	}

	return pluginResourceToAPI(*rendered), nil
}

// errPollGone reports that a poll is no longer there.
var errPollGone = errors.New("polls: the poll does not exist")

// pluginResourceToAPI converts a plugin resource into the API
// package's own.
//
// The two packages are siblings, and the API package does not import
// the plugin package — so the conversion happens here.
func pluginResourceToAPI(rendered plugin.Resource) api.Resource {
	relationships := map[string]api.Relationship{}
	for name, relationship := range rendered.Relationships {
		relationships[name] = api.Relationship{Data: relationship.Data}
	}

	return api.Resource{
		Type:          rendered.Type,
		ID:            rendered.ID,
		Attributes:    rendered.Attributes,
		Relationships: relationships,
	}
}

// nowString returns the current time in the format the poll's end date
// is stored in.
func nowString() string {
	return time.Now().UTC().Format("2006-01-02 15:04:05.000Z")
}

// errBadOptionIDs reports an unreadable selection.
var errBadOptionIDs = errors.New("polls: the option ids could not be read")
