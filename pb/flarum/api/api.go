package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/repository"
	"github.com/incurl/riff/pb/flarum/session"
)

// DefaultPageSize is the number of records a listing returns when the
// client does not ask for a different size.
const DefaultPageSize = 20

// MaxPageSize caps the number of records a listing returns.
const MaxPageSize = 100

// Server serves the forum's JSON:API surface.
//
// It owns the request-scoped state: the resolved actor and the permission
// cache. A Server is created per request, so nothing is shared between
// callers.
type Server struct {
	// app is the PocketBase app.
	app core.App
	// repo is the data access layer.
	repo *repository.Repository
	// sessions resolves the caller.
	sessions *session.Resolver
	// permissions answers access questions.
	permissions domain.PermissionChecker
	// basePath is the module's mount path.
	basePath string
	// apiPath is the JSON:API prefix, e.g. "/forum/api".
	apiPath string
	// logger logs server activity.
	logger *slog.Logger
	// bus is the event bus, optional.
	bus *flarumcore.EventBus
	// attributes holds the plugin-contributed attributes, keyed by
	// resource type.
	attributes map[string][]AttributeSource
	// attributeWriters holds the plugin-contributed WRITE sides of the
	// attributes.
	//
	// They are how a WRITABLE attribute reaches the database: upstream's
	// subscriptions extension sets the subscription through the
	// discussion resource's own PATCH, with no route of its own.
	attributeWriters map[string][]AttributeWriterSource
	// listFilters holds the plugin-contributed listing filters.
	//
	// They are how a plugin's own filter reaches the listing: the
	// subscriptions extension's `filter[subscription]` is a clause over
	// the extension's own table, and the core does not know that table.
	listFilters map[string][]ListFilterSource
	// listMutators holds the plugin-contributed changes to the
	// UNFILTERED listing.
	//
	// They are upstream's `addMutator`: the subscriptions extension drops
	// the discussions the reader has ignored from the all-discussions
	// page.
	listMutators map[string][]ListMutatorSource
	// relationships holds the plugin-contributed relationships.
	relationships map[string][]RelationshipSource
	// relationshipWriters holds the plugin-contributed WRITE sides of
	// the relationships.
	relationshipWriters map[string][]RelationshipWriterSource
	// postContributors holds the plugins' post-creation contributions.
	postContributors []PostContributor
	// resourceSerializers holds the plugin-contributed resource
	// serializers, keyed by their JSON:API type.
	//
	// They are how the `included` walk reaches a plugin's OWN resource
	// types — the polls extension's `polls`, `poll_options` and
	// `poll_votes`.
	resourceSerializers map[string]ResourceSerializer
	// defaultIncludes holds the plugin-contributed default include
	// paths, keyed by the resource type they hang off.
	//
	// They are upstream's `addDefaultInclude`: the polls extension adds
	// `['polls', 'polls.options', 'polls.myVotes', 'polls.myVotes.option']`
	// to the POST resource, and the frontend needs every link of those
	// chains in the response.
	defaultIncludes map[string][]string
	// pluginRelationships holds the plugin-contributed relations, keyed
	// by the resource type they hang off.
	//
	// They are the relations the `included` walk may follow on a
	// plugin's own resource type — the polls extension's poll carries
	// `options`, `votes` and `myVotes`.
	pluginRelationships map[string][]string
	// renderer renders a post's Markdown source into the HTML the
	// frontend displays.
	renderer ContentRenderer
	// extensions are the forum's plugins, by their RAW id.
	//
	// The admin application addresses a plugin by the FLATTENED id
	// (`vendor-name`) — it is a path segment — and the state table
	// records the RAW id, so the server needs both spellings.
	extensions map[string]ExtensionInfo
}

// ExtensionInfo describes one of the forum's plugins.
//
// It is the API server's own narrow view of a plugin: the id and the
// name are all the admin surface needs. The plugin package's Manifest
// is richer, and the API package does not import it — the two packages
// are siblings, and the dependency would point the wrong way.
type ExtensionInfo struct {
	// ID is the plugin's raw id, e.g. "riff/likes".
	ID string
	// Name is the plugin's display name.
	Name string
}

// ContentRenderer renders a post's Markdown source into HTML.
//
// It is an interface so the forum does not depend on the markdown
// package directly: the module binds a markdown service to it, and a
// plugin can replace the renderer through the container.
type ContentRenderer interface {
	// RenderHTML renders markdown source into an HTML fragment.
	RenderHTML(content []byte) (string, error)
}

// AttributeSource computes a plugin-contributed attribute.
type AttributeSource struct {
	// Name is the attribute name.
	Name string
	// Visible decides whether the attribute is present at all.
	//
	// It is upstream's `Field::visible()`, and nil means "always". An
	// INVISIBLE field is ABSENT from the document rather than null:
	// upstream's serializer does not emit it, and a null is a different
	// statement ("this field exists and has no value"). The distinction
	// matters for a field a frontend branches on —
	// `attribute<T[] | undefined>() ?? fallback` falls through for both,
	// but `'statisticsEntities' in attributes` does not.
	//
	// **THE PREDICATE TAKES THE REQUEST'S CONTEXT.** A predicate that asks
	// a permission needs the SAME answer the value computes, and the
	// answer is resolved against the request — so the context is what
	// carries the request's caches. A predicate that closed over the
	// boot context could not reach them, and asked the question again
	// for every resource on the page.
	Visible func(ctx context.Context, req AttributeRequest) bool
	// Value computes the attribute for a record.
	Value func(ctx context.Context, req AttributeRequest) (any, error)
}

// AttributeRequest is what an attribute source receives.
type AttributeRequest struct {
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
	// RecordID is the record the attribute belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// IsAdmin reports whether the actor is an administrator.
	//
	// Upstream gates a field's VISIBILITY on the actor
	// (`Field::visible(fn (object $model, Context $context) =>
	// $context->getActor()->isAdmin())`), which is how the Statistics
	// extension publishes `statisticsEntities` to administrators only. A
	// contributor that does not ask cannot port such a field, so the flag
	// travels with the request.
	IsAdmin bool
}

// RelationshipSource computes a plugin-contributed relationship.
type RelationshipSource struct {
	// Name is the relationship name.
	Name string
	// Type is the JSON:API type of the related resources.
	Type string
	// Many reports whether the relationship is to-many.
	Many bool
	// Resolve computes the related resource identifiers.
	Resolve func(ctx context.Context, req RelationshipRequest) ([]Identifier, error)
}

// RelationshipRequest is what a relationship source receives.
type RelationshipRequest struct {
	// App is the PocketBase app.
	//
	// A plugin's resolver reads its own collection, and the resolver has no
	// request to reach it through: a resource may be rendered from a hook
	// or, as the leaderboard does, from a plugin's own loop over rows.
	App core.App
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
	// RecordID is the record the relationship belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
}

// ResourceSerializer renders a plugin-owned JSON:API resource.
//
// It is upstream's `Extend\ApiResource`, and it is the extension point a
// plugin needs when it owns a resource TYPE of its own — the polls
// extension's `polls`, `poll_options` and `poll_votes`.
//
// The API package declares its OWN narrow interface rather than importing
// the plugin package's: the two are siblings, and the dependency would
// point the wrong way. The module (`pb/flarum/register.go`) adapts the
// plugin's declaration onto this one, which is the same shape as the
// existing `plugin.AttributeContributor` → `api.AttributeSource` adapter.
//
// Without it the `included` array cannot carry a plugin's resource, and
// a relationship to it resolves to `undefined` in the frontend: the
// frontend reads a relation out of the STORE, not out of the
// identifier, and the store is filled from `payload.included`.
type ResourceSerializer struct {
	// Type is the JSON:API resource type, e.g. "polls".
	Type string
	// Render renders one resource by id.
	//
	// It returns nil when the resource does not exist or the caller may
	// not see it: a missing resource is simply ABSENT from the
	// `included` array, which is not a failed request.
	Render func(ctx context.Context, req ResourceRequest) (*Resource, error)
}

// ResourceRequest is what a resource serializer receives.
type ResourceRequest struct {
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
	// ID is the id of the resource to render.
	ID string
	// IsAdmin reports whether the actor is an administrator.
	IsAdmin bool
	// Can reports whether the actor may perform an action on a subject.
	//
	// It is the forum's permission service, so a plugin's `can*`
	// attribute answers exactly what its own route answers.
	Can func(action, subjectType, subjectID string) bool
	// CanScoped reports whether the actor may perform an action on the
	// subject ALONE — the subject's own rules answer the question and
	// the global grant is not consulted.
	//
	// It is what a RESTRICTED tag asks.
	CanScoped func(action, subjectType, subjectID string) bool
}

// Options configures the API server.
type Options struct {
	// App is the PocketBase app.
	App core.App
	// Repository is the data access layer.
	Repository *repository.Repository
	// Sessions resolves the caller.
	Sessions *session.Resolver
	// Permissions answers access questions.
	Permissions domain.PermissionChecker
	// BasePath is the module's mount path.
	BasePath string
	// Logger logs server activity.
	Logger *slog.Logger
	// Bus is the event bus, optional.
	Bus *flarumcore.EventBus
	// Renderer renders a post's Markdown into HTML. It is required:
	// the frontend trusts and inserts `contentHtml` as-is, so the
	// forum must always produce a rendered body.
	Renderer ContentRenderer
	// Extensions are the forum's plugins, by their raw id.
	//
	// The admin surface needs them to map the FLATTENED id the
	// frontend addresses a plugin by onto the raw id the state table
	// records.
	Extensions map[string]ExtensionInfo
}

// NewServer returns an API server.
func NewServer(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	basePath := "/" + strings.Trim(opts.BasePath, "/")
	return &Server{
		app:                 opts.App,
		repo:                opts.Repository,
		sessions:            opts.Sessions,
		permissions:         opts.Permissions,
		basePath:            basePath,
		apiPath:             basePath + "/api",
		logger:              logger,
		bus:                 opts.Bus,
		renderer:            opts.Renderer,
		attributes:          map[string][]AttributeSource{},
		attributeWriters:    map[string][]AttributeWriterSource{},
		listFilters:         map[string][]ListFilterSource{},
		listMutators:        map[string][]ListMutatorSource{},
		relationships:       map[string][]RelationshipSource{},
		relationshipWriters: map[string][]RelationshipWriterSource{},
		resourceSerializers: map[string]ResourceSerializer{},
		defaultIncludes:     map[string][]string{},
		pluginRelationships: map[string][]string{},
	}
}

// SetExtensions records the forum's plugins for the admin surface.
//
// It is called by the module AFTER the plugins are registered: the API
// server is built before that, so the list is not known when it is
// constructed.
func (s *Server) SetExtensions(extensions map[string]ExtensionInfo) {
	s.extensions = extensions
}

// APIPath returns the JSON:API prefix.
func (s *Server) APIPath() string { return s.apiPath }

// BasePath returns the module's mount path.
func (s *Server) BasePath() string { return s.basePath }

// IsAdministrator reports whether an account administers the forum.
//
// A superuser always does, and so does a member of the administrator group
// (`forumgroupadmin`). It is exported for the plugins: upstream refuses to
// suspend an administrator (`Suspend\Listener\SavingUser`), and the rule
// is the forum's, not the plugin's to re-derive.
func (s *Server) IsAdministrator(userID string) bool {
	if userID == "" || s.repo == nil {
		return false
	}

	user, err := s.repo.UserByID(userID)
	if err != nil || user == nil {
		return false
	}

	return user.IsAdmin
}

// AddAttribute registers a plugin-contributed attribute.
//
// It is called by the plugin manager when a plugin declares an attribute
// contribution.
func (s *Server) AddAttribute(resourceType, name string, value func(ctx context.Context, req AttributeRequest) (any, error)) {
	s.attributes[resourceType] = append(s.attributes[resourceType], AttributeSource{Name: name, Value: value})
}

// AddVisibleAttribute registers a plugin-contributed attribute that is
// present only for the callers `visible` admits.
//
// It is upstream's `Extend\ApiResource(...)->fields(fn () => [
// Schema\Arr::make('statisticsEntities')->visible(...)])`: a field whose
// visibility is a property of the ACTOR, not of the record.
func (s *Server) AddVisibleAttribute(
	resourceType, name string,
	visible func(ctx context.Context, req AttributeRequest) bool,
	value func(ctx context.Context, req AttributeRequest) (any, error),
) {
	s.attributes[resourceType] = append(s.attributes[resourceType], AttributeSource{Name: name, Visible: visible, Value: value})
}

// AddRelationship registers a plugin-contributed relationship.
func (s *Server) AddRelationship(resourceType, name, relatedType string, many bool, resolve func(ctx context.Context, req RelationshipRequest) ([]Identifier, error)) {
	s.relationships[resourceType] = append(s.relationships[resourceType], RelationshipSource{
		Name: name, Type: relatedType, Many: many, Resolve: resolve,
	})
}

// AddRelationshipWriter registers the write side of a
// plugin-contributed relationship.
//
// The core does not know which relationships are writable — that is the
// extension's business — so a plugin declares it here and the core
// calls it when a request carries the relationship.
func (s *Server) AddRelationshipWriter(resourceType, name string, write func(ctx context.Context, req RelationshipWriteRequest) error) {
	s.relationshipWriters[resourceType] = append(s.relationshipWriters[resourceType], RelationshipWriterSource{
		Name: name, Write: write,
	})
}

// AddAttributeWriter registers the write side of a plugin-contributed
// attribute.
//
// The core does not know which attributes are writable — that is the
// extension's business — so a plugin declares it here and the core
// calls it when a request carries the attribute.
//
// It is the attribute twin of [Server.AddRelationshipWriter]: upstream's
// subscriptions extension writes the subscription through the discussion
// resource's own PATCH, with no route of its own.
func (s *Server) AddAttributeWriter(resourceType, name string, write func(ctx context.Context, req AttributeWriteRequest) error) {
	s.attributeWriters[resourceType] = append(s.attributeWriters[resourceType], AttributeWriterSource{
		Name: name, Write: write,
	})
}

// AddListFilter registers a plugin-contributed listing filter.
//
// The core does not know which filters exist — that is the extension's
// business — so a plugin declares one here and the core asks it for a
// clause when the request carries the filter.
//
// It is upstream's `Extend\SearchDriver(...)->addFilter(...)`: the
// subscriptions extension's `filter[subscription]` is a clause over the
// extension's own table.
func (s *Server) AddListFilter(resourceType, name string, clause func(ctx context.Context, req ListFilterRequest) (dbx.Expression, error)) {
	s.listFilters[resourceType] = append(s.listFilters[resourceType], ListFilterSource{
		Name: name, Clause: clause,
	})
}

// AddListMutator registers a plugin's change to the UNFILTERED listing.
//
// It is upstream's `Extend\SearchDriver(...)->addMutator(...)`: the
// subscriptions extension's `HideIgnoredFromAllDiscussionsPage` drops the
// discussions the reader has ignored from the all-discussions page.
func (s *Server) AddListMutator(resourceType string, mutate func(ctx context.Context, req ListMutatorRequest) (dbx.Expression, error)) {
	s.listMutators[resourceType] = append(s.listMutators[resourceType], ListMutatorSource{
		Mutate: mutate,
	})
}

// AddPostContributor registers a plugin's post-creation contribution.
//
// It is called by the plugin manager when a plugin declares one, and the
// contributors run inside the transaction that creates a post — see
// [PostContributor].
func (s *Server) AddPostContributor(contributor PostContributor) {
	if contributor.Contribute == nil {
		return
	}
	s.postContributors = append(s.postContributors, contributor)
}

// contributePost runs every registered contributor for a post that was
// just created inside txApp.
//
// The FIRST error stops the chain and is returned to the caller, which
// rolls the transaction back: a post whose plugin data could not be
// written is not a post the composer should report as created.
//
// **`can` IS BUILT BY THE CALLER, BEFORE THE TRANSACTION.** Resolving the
// caller here would re-run the session resolver — and its PAT branch writes
// `last_used_at` through the outer app, which deadlocks against the write
// lock this transaction holds. See [Server.permissionCheckerForActor].
func (s *Server) contributePost(ctx context.Context, e *core.RequestEvent, txApp core.App, actorID, discussionID, postID string, attributes map[string]any, can func(action, subjectType, subjectID string) bool) error {
	for _, contributor := range s.postContributors {
		err := contributor.Contribute(ctx, PostContribution{
			Event:        e,
			App:          txApp,
			ActorID:      actorID,
			DiscussionID: discussionID,
			PostID:       postID,
			Attributes:   attributes,
			Can:          can,
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// AddResourceSerializer registers a plugin-owned JSON:API resource type.
//
// It is called by the plugin manager when a plugin declares a resource
// serializer, and it is what lets the `included` walk carry a plugin's
// own resources — the polls extension's `polls`, `poll_options` and
// `poll_votes`.
//
// A serializer for a type that is already registered REPLACES the
// earlier one: the last registration wins, which is the same rule the
// container's bindings follow.
func (s *Server) AddResourceSerializer(serializer ResourceSerializer) {
	if serializer.Type == "" || serializer.Render == nil {
		return
	}
	s.resourceSerializers[serializer.Type] = serializer
}

// AddDefaultInclude registers a plugin's default include paths for a
// resource type.
//
// It is upstream's `addDefaultInclude`: the polls extension adds
// `['polls', 'polls.options', 'polls.myVotes', 'polls.myVotes.option']`
// to the POST resource, so a post's poll arrives with its options and
// with the reader's own votes.
//
// The paths are DOTTED chains, exactly as upstream spells them, and the
// walk follows every hop.
func (s *Server) AddDefaultInclude(resourceType string, paths []string) {
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		s.defaultIncludes[resourceType] = append(s.defaultIncludes[resourceType], path)
	}
}

// AddPluginRelationship records a plugin's own relation on a resource
// type, so the `included` walk knows it may follow it.
//
// The walk's set of followable relations is otherwise the core's own,
// and a plugin's relation would be dropped as "a relation this
// resource type does not carry" — the identifier would travel, but the
// RESOURCE behind it would not, and the frontend would read the
// relation as absent.
func (s *Server) AddPluginRelationship(resourceType, name string) {
	if resourceType == "" || name == "" {
		return
	}
	s.pluginRelationships[resourceType] = append(s.pluginRelationships[resourceType], name)
}

// applyPluginRelationships fills in the relationships the plugins
// contributed for a resource type.
//
// It is the relationship twin of [Server.applyPluginAttributes], and the
// same reasoning applies: a plugin DECLARES a relation through
// `AddRelationship`, and a resource that never consults the table carries
// the relation nowhere. The frontend then reads `user.ranks()` as
// undefined — the identifiers exist in the database, the declaration
// exists in the plugin, and the wire has neither.
//
// It used to be applied to POSTS only, which is why a plugin's relation on
// a user (`ranks`) or on a discussion reached no response at all.
func (s *Server) applyPluginRelationships(ctx context.Context, resource *Resource, actorID, recordID string) error {
	sources := s.relationships[resource.Type]
	if len(sources) == 0 {
		return nil
	}

	for _, source := range sources {
		identifiers, err := source.Resolve(ctx, RelationshipRequest{
			App:      s.app,
			ActorID:  actorID,
			RecordID: recordID,
			Type:     resource.Type,
		})
		if err != nil {
			return err
		}

		if resource.Relationships == nil {
			resource.Relationships = map[string]Relationship{}
		}

		switch {
		case source.Many:
			resource.Relationships[source.Name] = Relationship{Data: identifiers}
		case len(identifiers) > 0:
			resource.Relationships[source.Name] = Relationship{Data: identifiers[0]}
		default:
			resource.Relationships[source.Name] = Relationship{Data: nil}
		}
	}

	return nil
}

// RelationshipWriterSource is a plugin's write side of a relationship.
type RelationshipWriterSource struct {
	// Name is the relationship name.
	Name string
	// Write applies the relationship's identifiers to the record.
	Write func(ctx context.Context, req RelationshipWriteRequest) error
}

// AttributeWriterSource is a plugin's write side of an attribute.
type AttributeWriterSource struct {
	// Name is the attribute name.
	Name string
	// Write applies the attribute's value to the record.
	Write func(ctx context.Context, req AttributeWriteRequest) error
}

// ListFilterSource is a plugin's own listing filter.
type ListFilterSource struct {
	// Name is the filter's name, e.g. "subscription".
	Name string
	// Clause builds the filter's clause.
	//
	// It returns nil when the request carries no such filter.
	Clause func(ctx context.Context, req ListFilterRequest) (dbx.Expression, error)
}

// ListFilterRequest is what a list filter receives.
type ListFilterRequest struct {
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
	// Values are the filter's values, as the request carried them.
	Values []string
	// Negated reports whether the request carried the NEGATED spelling.
	Negated bool
}

// ListMutatorSource is a plugin's change to the unfiltered listing.
type ListMutatorSource struct {
	// Mutate builds the mutator's clause.
	//
	// It returns nil when the mutator has nothing to say.
	Mutate func(ctx context.Context, req ListMutatorRequest) (dbx.Expression, error)
}

// ListMutatorRequest is what a list mutator receives.
type ListMutatorRequest struct {
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
}

// AttributeWriteRequest is what an attribute writer receives.
type AttributeWriteRequest struct {
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
	// RecordID is the id of the record the attribute belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// Value is the value the client sent.
	//
	// It is `any`, because the client sent JSON: an attribute may be a
	// string, a number, a boolean or null, and the plugin decides what
	// its own attribute means. A nil value is an EXPLICIT null — the
	// client sent it — and not an absent attribute.
	Value any
	// Creating reports whether the record is being created.
	Creating bool
}

// PostContributor contributes to a post as it is CREATED.
//
// It is upstream's `Post\Event\Saving` listener, adapted to a seam: a
// plugin that owns data hanging off a new post but not a column on it
// (the polls extension's poll) reads the request's attributes and writes
// its own rows. The contribution runs INSIDE the post's transaction, so
// a payload that cannot be honoured rolls the post back rather than
// leaving a 201 for a post whose data was lost.
//
// The API package declares its OWN narrow type rather than importing
// the plugin package's: the two are siblings, and the dependency would
// point the wrong way. The module adapts one onto the other.
type PostContributor struct {
	// PluginID is the owning plugin.
	PluginID string
	// Contribute applies the plugin's part of the creation.
	Contribute func(ctx context.Context, req PostContribution) error
}

// PostContribution is what a [PostContributor] receives.
type PostContribution struct {
	// Event is the request being served.
	Event *core.RequestEvent
	// App is the TRANSACTION-BOUND app: every write goes through it.
	App core.App
	// ActorID is the id of the account creating the post.
	ActorID string
	// DiscussionID is the discussion the post belongs to.
	DiscussionID string
	// PostID is the post that was just written, inside [App].
	PostID string
	// Attributes is the request's `data.attributes`, verbatim.
	//
	// Upstream carries the poll there (`attributes.poll`): the seam is
	// generic, and a plugin reads its own key.
	Attributes map[string]any
	// Can reports whether the actor may perform an action on a subject.
	//
	// A contributor runs from a CORE route, and a core route never puts
	// the API server in the request context — `api.Can` would answer
	// "the forum is not available". The handler supplies this, built from
	// the caller it already resolved and BEFORE the transaction opens;
	// resolving inside would deadlock a PAT's `last_used_at` write
	// against the transaction's lock.
	Can func(action, subjectType, subjectID string) bool
}

// RelationshipWriteRequest is what a relationship writer receives.
type RelationshipWriteRequest struct {
	// ActorID is the acting user's id, empty for anonymous.
	ActorID string
	// RecordID is the id of the record the relationship belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// IDs are the related resource ids the client named.
	IDs []string
	// Creating reports whether the record is being created.
	Creating bool
}

// listMutatorClauses builds the clauses the plugins' own mutators ask for.
//
// It is upstream's `Extend\SearchDriver(...)->addMutator(...)`: the
// subscriptions extension's `HideIgnoredFromAllDiscussionsPage` drops the
// discussions the reader has ignored, and it does so ONLY on the
// all-discussions page.
//
// **THE CORE DECIDES WHEN THE LISTING IS UNFILTERED.** The mutator does
// not get to decide: a plugin that dropped the ignored discussions from
// a FILTERED listing would hide a discussion the reader asked for by
// name — and the reader's own "show me what I follow" filter would
// answer with the ignored discussions in it.
func (s *Server) listMutatorClauses(ctx context.Context, e *core.RequestEvent, resourceType string, unfiltered bool) ([]dbx.Expression, error) {
	sources := s.listMutators[resourceType]
	if len(sources) == 0 || !unfiltered {
		return nil, nil
	}

	actorID := s.actor(e).ID()

	var clauses []dbx.Expression
	for _, source := range sources {
		clause, err := source.Mutate(ctx, ListMutatorRequest{
			ActorID: actorID,
		})
		if err != nil {
			return nil, err
		}
		if clause == nil {
			continue
		}

		clauses = append(clauses, clause)
	}

	return clauses, nil
}

// listFilterClauses builds the clauses the plugins' own filters ask for.
// It is upstream's `Extend\SearchDriver(...)->addFilter(...)`: the
// subscriptions extension adds `filter[subscription]` to the discussion
// searcher, and the core does not know that filter or the table it reads.
//
// **THE NEGATED SPELLING IS A SEPARATE FILTER.** A request may carry
// `filter[subscription]=follow` AND `filter[-subscription]=ignore`, and
// they are two questions with two answers — so each is asked separately
// and both clauses apply.
//
// **A FILTER THE REQUEST DOES NOT CARRY IS NOT ASKED FOR.** The plugin
// returns nil for it, and the listing is the core's listing.
func (s *Server) listFilterClauses(ctx context.Context, e *core.RequestEvent, resourceType string) ([]dbx.Expression, error) {
	sources := s.listFilters[resourceType]
	if len(sources) == 0 {
		return nil, nil
	}

	query := e.Request.URL.Query()
	actorID := s.actor(e).ID()

	var clauses []dbx.Expression
	for _, source := range sources {
		for _, spelling := range []struct {
			key     string
			negated bool
		}{
			{key: "filter[" + source.Name + "]"},
			{key: "filter[-" + source.Name + "]", negated: true},
		} {
			values := query[spelling.key]
			if len(values) == 0 {
				continue
			}

			clause, err := source.Clause(ctx, ListFilterRequest{
				ActorID: actorID,
				Values:  values,
				Negated: spelling.negated,
			})
			if err != nil {
				return nil, err
			}
			if clause == nil {
				continue
			}

			clauses = append(clauses, clause)
		}
	}

	return clauses, nil
}

// writeAttributes applies the writable attributes a request carries.
//
// It is the attribute twin of [Server.writeRelationships], and it exists
// for the same reason: upstream's subscriptions extension sets the
// subscription through the discussion resource's own PATCH
// (`data.attributes.subscription`), with no route of its own, so the core
// needs a seam for a plugin to consume a scalar attribute.
//
// **AN ATTRIBUTE THE REQUEST DOES NOT CARRY IS LEFT ALONE.** Upstream's
// own test `updating_a_discussion_without_attributes_leaves_the_
// subscription_alone` pins this: a PATCH may carry only relationships
// (moving a discussion to another tag, for instance), and it must not
// clear the reader's subscription.
//
// **AN EXPLICIT NULL IS NOT AN ABSENT ATTRIBUTE.** The client sent the
// null, and upstream's nullable attribute is cleared by it — which is how
// a reader unfollows a discussion.
func (s *Server) writeAttributes(e *core.RequestEvent, resourceType, recordID string, creating bool, attributes map[string]any) error {
	writers := s.attributeWriters[resourceType]
	if len(writers) == 0 || len(attributes) == 0 {
		return nil
	}

	for _, writer := range writers {
		value, present := attributes[writer.Name]
		if !present {
			continue
		}

		request := AttributeWriteRequest{
			ActorID:  s.actor(e).ID(),
			RecordID: recordID,
			Type:     resourceType,
			Value:    value,
			Creating: creating,
		}
		if err := writer.Write(s.serverContext(), request); err != nil {
			return err
		}
	}

	return nil
}

// writeRelationships applies the writable relationships a request
// carries.
//
// It is called by the mutation handlers after the record is written,
// because the relationship may name the record's own id (a discussion's
// tags, for instance, can only be attached once the discussion exists).
//
// A relationship the request does not carry is left alone: the client
// named no tags, so the discussion keeps the tags it has.
func (s *Server) writeRelationships(e *core.RequestEvent, resourceType, recordID string, creating bool, relationships map[string]any) error {
	writers := s.relationshipWriters[resourceType]
	if len(writers) == 0 || len(relationships) == 0 {
		return nil
	}

	for _, writer := range writers {
		relationship, present := relationships[writer.Name].(map[string]any)
		if !present {
			continue
		}

		ids, err := relationshipIDs(relationship)
		if err != nil {
			return err
		}

		request := RelationshipWriteRequest{
			ActorID:  s.actor(e).ID(),
			RecordID: recordID,
			Type:     resourceType,
			IDs:      ids,
			Creating: creating,
		}
		if err := writer.Write(s.serverContext(), request); err != nil {
			return err
		}
	}

	return nil
}

// relationshipIDs reads a relationship's identifiers from a request
// body.
//
// The JSON:API shape is `{"data": [{"id": "…"}, …]}` for a to-many
// relationship and `{"data": {"id": "…"}}` for a to-one one.
func relationshipIDs(relationship map[string]any) ([]string, error) {
	data, ok := relationship["data"]
	if !ok {
		return nil, nil
	}

	switch typed := data.(type) {
	case []any:
		ids := make([]string, 0, len(typed))
		for _, item := range typed {
			identifier, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, ok := identifier["id"].(string)
			if !ok {
				continue
			}
			ids = append(ids, id)
		}
		return ids, nil
	case map[string]any:
		id, ok := typed["id"].(string)
		if !ok {
			return nil, nil
		}
		return []string{id}, nil
	default:
		return nil, nil
	}
}

// actor resolves the request's caller.
//
// A failure to resolve is not fatal: an anonymous caller is a valid
// caller, and a broken credential is treated as no credential.
func (s *Server) actor(e *core.RequestEvent) session.Actor {
	actor, err := s.sessions.Resolve(e)
	if err != nil {
		s.logger.Debug("forum: could not resolve the caller", slog.String("error", err.Error()))
		return session.Actor{}
	}
	return actor
}

// actorHasForumProfile reports whether the caller is a row in the shared
// `users` collection.
//
// THE AUTHOR COLUMNS ARE RELATIONS TO THAT COLLECTION, and a PocketBase
// superuser is an administrator of the forum without being a record in it. So
// stamping a superuser as an author fails the relation validation deep inside
// the save, and the write answered **500 "The request could not be completed."**
// with nothing logged: the operator — who is exactly the account that is a
// superuser and not a `users` row — could not start a discussion at all, while
// the forum document told the UI `canStartDiscussion: true` and the composer
// opened.
//
// The authoring paths therefore ask this first and refuse with a message the
// reader can act on, and the `can*` flags that draw the controls ask it too. An
// affordance that can only fail is worse than an absent one.
//
// **THE RESOLVED CALLER ANSWERS IT.** The session resolver reads the caller's
// `users` row to build the actor, and the actor CARRIES that row
// (`session.Actor.Record`). Reading it again here was a query per ASK — and
// the discussion builder asks it for every discussion on the page, so a
// listing read the caller's account (and its profile and its memberships)
// once per row.
//
// A PocketBase superuser is the case the check exists for: the resolver
// resolved it from the `_superusers` collection, which is not `users`, so the
// row is absent and the answer is "no".
func (s *Server) actorHasForumProfile(e *core.RequestEvent) bool {
	actor := s.actor(e)
	if actor.ID() == "" {
		return false
	}

	// The record the resolver found. A record from the shared `users`
	// collection is a forum account; a superuser's record is from
	// `_superusers`, and the forum has no row for it.
	if actor.Record == nil {
		return false
	}

	return actor.Record.Collection().Name == repository.SharedUsersCollection
}

// errNoForumProfile is the refusal a superuser-without-a-profile gets when it
// tries to author content.
func errNoForumProfile() *apiError {
	return errForbidden(
		"This PocketBase superuser has no forum profile, so it cannot author content. " +
			"Sign in with a forum account to post, reply or react.",
	)
}

// serverContext returns a context carrying this server.
//
// The relationship writer is called BY the server, and a plugin's
// writer has to ask the forum's own questions — the discussion's
// author rule, the forum's settings — which live on the server. The
// request's own context carries the server only for the PLUGIN routes
// (the module's wrapper attaches it), so the core's own mutation
// handlers cannot rely on it.
func (s *Server) serverContext() context.Context {
	return serverContext(context.Background(), s)
}

// actorFor builds a session actor for an account id.
//
// It is the form a plugin's write path uses: the relationship writer
// runs from the mutation handler, and it knows WHO is writing but has
// no request to resolve.
//
// **THE ACCOUNT'S GROUPS ARE READ HERE**, because there is no session
// resolver to have read them: the actor is built by hand, and the
// permission layer asks the session's projection for the groups
// (`api.domainActorOf` → `domain.ActorFor`).
func (s *Server) actorFor(actorID string) (session.Actor, error) {
	if actorID == "" {
		return session.Actor{}, nil
	}

	user, err := s.repo.UserByID(actorID)
	if err != nil {
		return session.Actor{}, err
	}
	if user == nil {
		return session.Actor{}, nil
	}

	// `UserByID` reads the memberships for the account it projects, so
	// they are already on the user.
	return session.Actor{User: user}, nil
}

// domainActor projects the session actor onto the domain actor.
func (s *Server) domainActor(e *core.RequestEvent) domain.Actor {
	return s.domainActorOf(s.actor(e))
}

// domainActorOf projects a session actor onto the domain actor.
//
// **THE ACTOR'S GROUPS ARE ALREADY ON THE SESSION ACTOR.** The session
// resolver read the account with its group memberships (`domain.User.Groups`).
// Reading them again here was a query per PERMISSION CHECK — and a page of
// twenty posts asks the permission service dozens of questions, so the
// `forum_group_users` table was read hundreds of times for one listing.
//
// **AN EMPTY LIST IS AN ANSWER, NOT A MISSING VALUE.** An account that is
// in no group has an empty slice, and treating that as "not read yet" made
// every such caller re-read the table — forever, on every check. The
// resolver is the only place that knows whether the memberships were read,
// so the fallback exists only for an actor built by hand (a plugin's
// `actorFor`), and it is reached through a separate helper.
func (*Server) domainActorOf(actor session.Actor) domain.Actor {
	if actor.User == nil {
		return domain.Actor{}
	}
	// A suspended account is treated as a guest, exactly as upstream's
	// `flarum/suspend` does. Administrators are exempt: upstream refuses
	// to suspend one at all.
	if !actor.User.IsAdmin && !actor.User.SuspendedUntil.IsZero() && actor.User.SuspendedUntil.After(time.Now()) {
		return domain.SuspendedActor(actor.User.ID, actor.User.IsAdmin)
	}

	return domain.ActorFor(actor.User.ID, actor.User.IsAdmin, actor.User.Groups)
}

// can reports whether the caller may perform the action.
func (s *Server) can(e *core.RequestEvent, action, subjectType, subjectID string) bool {
	allowed, err := s.permissions.Can(e.Request.Context(), s.domainActor(e), action, subjectType, subjectID)
	if err != nil {
		s.logger.Error("forum: permission check failed",
			slog.String("action", action),
			slog.String("error", err.Error()),
		)
		return false
	}
	return allowed
}

// permissionChecker returns a permission checker for a plugin's
// resource serializer.
//
// It is the forum's own permission service, so a plugin's `can*`
// attribute answers exactly what its own route answers. The caller is
// resolved ONCE, so a resource carrying several plugin-contributed
// `can*` attributes does not read the account and its groups once per
// attribute.
func (s *Server) permissionChecker(e *core.RequestEvent) func(action, subjectType, subjectID string) bool {
	return s.permissionCheckerForActor(e.Request.Context(), s.actor(e))
}

// permissionCheckerForActor is [Server.permissionChecker] for a caller that
// has ALREADY been resolved.
//
// It exists because of a deadlock, not for tidiness: the post-creation
// contributor runs INSIDE the post's transaction, and resolving the caller
// there re-runs the session resolver — whose PAT branch writes
// `last_used_at` through the OUTER app. That write waits for the write lock
// the transaction holds, and the transaction waits for the write: the request
// hangs until the client gives up. `TestForum_APersonalAccessTokenWrites`
// caught it, 8 minutes into a run.
//
// So the handler resolves the caller ONCE, before the transaction, and passes
// this closure down.
func (s *Server) permissionCheckerForActor(ctx context.Context, actor session.Actor) func(action, subjectType, subjectID string) bool {
	domainActor := s.domainActorOf(actor)

	return func(action, subjectType, subjectID string) bool {
		// No guest short-circuit: the permission service resolves an
		// unauthenticated caller onto the GUEST group itself, which is how a
		// guest holds `viewForum` at all. Returning false for an empty id
		// made every guest-facing `can*` attribute disagree with the route
		// that serves the same permission.
		allowed, err := s.permissions.Can(ctx, domainActor, action, subjectType, subjectID)
		if err != nil {
			s.logger.Error("forum: permission check failed",
				slog.String("action", action),
				slog.String("error", err.Error()),
			)
			return false
		}
		return allowed
	}
}

// permissionCheckerScoped is the scoped form of
// [Server.permissionChecker]: the subject's own rules answer the
// question, and the global grant is not consulted.
//
// It is what a RESTRICTED tag asks, and it is upstream's exact match —
// see [domain.PermissionChecker.CanScoped].
func (s *Server) permissionCheckerScoped(e *core.RequestEvent) func(action, subjectType, subjectID string) bool {
	actor := s.domainActor(e)
	ctx := e.Request.Context()

	return func(action, subjectType, subjectID string) bool {
		allowed, err := s.permissions.CanScoped(ctx, actor, action, subjectType, subjectID)
		if err != nil {
			s.logger.Error("forum: permission check failed",
				slog.String("action", action),
				slog.String("error", err.Error()),
			)
			return false
		}
		return allowed
	}
}

// canDeletePost reports whether the caller may delete a post.
//
// The same author rule as [Server.canEditPost].
func (s *Server) canDeletePost(e *core.RequestEvent, postID string) (bool, error) {
	return s.canDeletePostWith(e, postID, nil)
}

// canDeletePostWith is [Server.canDeletePost] with the post already in hand.
//
// A listing holds the post it is rendering, so re-reading it here was a query
// per post for a row the caller already had.
func (s *Server) canDeletePostWith(e *core.RequestEvent, postID string, post *domain.Post) (bool, error) {
	actor := s.actor(e)
	if !actor.IsAuthenticated() {
		return false, nil
	}

	if post == nil {
		found, err := s.repo.FindPost(postID)
		if err != nil {
			return false, err
		}
		post = found
	}

	if post.UserID == actor.User.ID {
		return true, nil
	}

	return s.canAsModerator(e, domain.PermissionDeletePost, TypePost, post.ID)
}

// canDeleteDiscussion reports whether the caller may delete a
// discussion: the account that started it, or a caller with a moderator
// grant.
//
// The author rule matches [Server.canEditDiscussion].
func (s *Server) canDeleteDiscussion(e *core.RequestEvent, discussion *domain.Discussion) bool {
	actor := s.actor(e)
	if !actor.IsAuthenticated() {
		return false
	}

	if discussion.UserID == actor.User.ID {
		return true
	}

	allowed, err := s.canAsModerator(e, domain.PermissionDeleteDiscussion, TypeDiscussion, discussion.ID)
	if err != nil {
		s.logger.Error("forum: permission check failed",
			slog.String("action", domain.PermissionDeleteDiscussion),
			slog.String("error", err.Error()),
		)
		return false
	}
	return allowed
}

// canAsModerator reports whether the caller holds a permission that was
// granted to a group OTHER than the implicit member group.
//
// The implicit member group is every signed-in caller, so a row for it
// carries no information about the individual. A row for another group
// (an explicit moderator group) does: it names a set of accounts.
//
// An administrator holds every permission outright, so they never need
// a row.
func (s *Server) canAsModerator(e *core.RequestEvent, action, subjectType, subjectID string) (bool, error) {
	actor := s.domainActor(e)
	if actor.IsAdmin {
		return true, nil
	}

	return s.permissions.CanAsModerator(e.Request.Context(), actor, action, subjectType, subjectID)
}

// allowWithinWindow reports whether a policy window permits the
// action, given the setting that governs it.
//
// It is upstream's shape, which the core's DiscussionPolicy::rename,
// the core's PostPolicy::edit and the tags extension's
// DiscussionPolicy::tag all share:
//
//   - "-1"    — always;
//   - "reply" — the "until somebody answers" window, whose predicate
//     differs per ability (see the callers);
//   - a number — for that many minutes after the subject was created.
//
// An unset or unparsable setting permits nothing.
func allowWithinWindow(setting string, createdAt time.Time, replyWindow bool) bool {
	switch setting {
	case "-1":
		return true
	case "reply":
		return replyWindow
	}

	minutes, err := strconv.Atoi(strings.TrimSpace(setting))
	if err != nil {
		return false
	}

	return time.Since(createdAt) < time.Duration(minutes)*time.Minute
}

// CanRenameDiscussion reports whether the caller may rename a
// discussion: the account that started it, while the
// `allow_renaming` setting permits it.
//
// It mirrors upstream's `DiscussionPolicy::rename()`, which requires
// the author AND the ability to reply AND the setting. The moderator
// grant is separate: upstream's `discussion.rename` group permission
// reaches the same action through `can()`.
func (s *Server) canRenameDiscussion(e *core.RequestEvent, discussionID string) (bool, error) {
	discussion, err := s.repo.FindDiscussion(discussionID)
	if err != nil {
		return false, err
	}

	return s.canRenameDiscussionWith(e, discussion)
}

// canRenameDiscussionWith is [Server.canRenameDiscussion] for a discussion
// the caller ALREADY holds.
//
// The discussion is the row the question is about, and reading it again was
// a query per question: the discussion builder asks this for every
// discussion on the page, and each answer re-read the row the builder was
// already holding.
func (s *Server) canRenameDiscussionWith(e *core.RequestEvent, discussion *domain.Discussion) (bool, error) {
	actor := s.actor(e)
	if !actor.IsAuthenticated() {
		return false, nil
	}

	discussionID := discussion.ID

	// The moderator's grant: upstream's `discussion.rename` group
	// permission.
	allowed, err := s.permissions.CanAsModerator(e.Request.Context(), s.domainActor(e),
		domain.PermissionEditDiscussion, TypeDiscussion, discussionID)
	if err != nil {
		return false, err
	}
	if allowed {
		return true, nil
	}

	// The author's own, while the setting permits it.
	if discussion.UserID != actor.User.ID {
		return false, nil
	}

	canReply, err := s.permissions.Can(e.Request.Context(), s.domainActor(e), domain.PermissionReply, TypeDiscussion, discussionID)
	if err != nil {
		return false, err
	}
	if !canReply {
		return false, nil
	}

	setting, err := s.settingValue(allowRenamingSetting)
	if err != nil {
		return false, err
	}

	// "reply" means: while nobody has answered yet.
	return allowWithinWindow(setting, discussion.CreatedAt, discussion.ParticipantCount <= 1), nil
}

// CanEditPostAsAuthor reports whether the caller may edit a post they
// wrote, while the `allow_post_editing` setting permits it.
//
// It mirrors upstream's `PostPolicy::edit()`, which requires the
// author AND the ability to reply AND the setting. The moderator's
// grant is separate: upstream's `discussion.editPosts` group
// permission.
func (s *Server) canEditPostAsAuthor(e *core.RequestEvent, postID string) (bool, error) {
	return s.canEditPostAsAuthorWith(e, postID, nil)
}

// canEditPostAsAuthorWith is [Server.canEditPostAsAuthor] with the post
// already in hand.
//
// The caller (the resource builder) HAS the post — it is building the
// resource for it — so re-reading it was a query per post on every listing,
// for a row the caller was already holding. A nil post means "read it".
func (s *Server) canEditPostAsAuthorWith(e *core.RequestEvent, postID string, post *domain.Post) (bool, error) {
	ctx := e.Request.Context()

	return s.canActorEditPost(ctx, s.domainActor(e), postID, post)
}

// canActorEditPost is the ownership rule, taking the ACTOR rather than a
// request.
//
// It is split out because a plugin ATTRIBUTE has no request event: its value
// function receives the context and the actor's id. Both paths have to ask the
// same question — the flag a plugin renders and the endpoint it calls must
// agree, or the UI offers a control the server refuses.
func (s *Server) canActorEditPost(ctx context.Context, actor domain.Actor, postID string, post *domain.Post) (bool, error) {
	if !actor.IsAuthenticated() {
		return false, nil
	}

	if post == nil {
		found, err := s.repo.FindPost(postID)
		if err != nil {
			return false, err
		}
		post = found
	}

	// The moderator's grant.
	allowed, err := s.permissions.CanAsModerator(ctx, actor,
		domain.PermissionEditPost, TypePost, postID)
	if err != nil {
		return false, err
	}
	if allowed {
		return true, nil
	}

	// The author's own, while the setting permits it.
	if post.UserID != actor.UserID {
		return false, nil
	}

	canReply, err := s.permissions.Can(ctx, actor, domain.PermissionReply, TypeDiscussion, post.DiscussionID)
	if err != nil {
		return false, err
	}
	if !canReply {
		return false, nil
	}

	setting, err := s.settingValue(allowPostEditingSetting)
	if err != nil {
		return false, err
	}

	// "reply" means: while the post is the last one, so the author may
	// fix a typo until somebody answers.
	discussion, err := s.repo.FindDiscussion(post.DiscussionID)
	if err != nil {
		return false, err
	}

	return allowWithinWindow(setting, post.CreatedAt, post.Number >= discussion.LastPostNumber), nil
}

// allowRenamingSetting and allowPostEditingSetting are the settings
// that govern whether an author may rename a discussion or edit a
// post.
//
// The names are upstream's.
const (
	allowRenamingSetting     = "allow_renaming"
	allowPostEditingSetting  = "allow_post_editing"
	allowHideOwnPostsSetting = "allow_hide_own_posts"
)

// CanTagDiscussion reports whether the caller may change a
// discussion's tags.
//
// It mirrors upstream Flarum's tags extension, whose
// `Access\\DiscussionPolicy::tag()` is the authority:
//
//   - the AUTHOR of the discussion, and
//   - only while the `allow_tag_change` setting permits it.
//
// The setting has upstream's three shapes:
//
//   - "-1"    — always;
//   - "reply" — while the discussion has one participant (so the
//     author may tag their own topic before anyone answers);
//   - a number — for that many minutes after the discussion was
//     created.
//
// An UNSET setting permits nothing, which is upstream's default: the
// permission is off until an administrator turns it on.
//
// The moderator grant is deliberately NOT part of this: upstream's
// `tag` ability is a POLICY, not a group permission, so a moderator
// group row does not widen it.
func (s *Server) canTagDiscussion(e *core.RequestEvent, discussionID string) (bool, error) {
	actor := s.actor(e)
	if !actor.IsAuthenticated() {
		return false, nil
	}

	return s.canTagDiscussionAs(e.Request.Context(), actor, discussionID)
}

// canTagDiscussionAs reports whether an ACTOR may change a
// discussion's tags.
//
// It is the form a plugin's write path uses: the relationship writer
// runs from the mutation handler, and it has no request event of its
// own, but it still has to ask the same question the `canTag`
// attribute answers — otherwise the flag and the write would disagree.
func (s *Server) canTagDiscussionAs(ctx context.Context, actor session.Actor, discussionID string) (bool, error) {
	discussion, err := s.repo.FindDiscussion(discussionID)
	if err != nil {
		return false, err
	}

	return s.canTagDiscussionWith(ctx, actor, discussion)
}

// canTagDiscussionWith is [Server.canTagDiscussionAs] for a discussion the
// caller ALREADY holds.
//
// The discussion is the row the question is about, and reading it again was
// a query per question — the discussion builder asks this for every
// discussion on the page.
func (s *Server) canTagDiscussionWith(ctx context.Context, actor session.Actor, discussion *domain.Discussion) (bool, error) {
	if !actor.IsAuthenticated() {
		return false, nil
	}

	discussionID := discussion.ID

	// Only the author may tag their own discussion.
	if discussion.UserID != actor.User.ID {
		return false, nil
	}

	// The author must also be able to reply, which is upstream's
	// condition on the policy.
	canReply, err := s.permissions.Can(ctx, s.domainActorOf(actor), domain.PermissionReply, TypeDiscussion, discussionID)
	if err != nil {
		return false, err
	}
	if !canReply {
		return false, nil
	}

	allow, err := s.settingValue(AllowTagChangeSetting)
	if err != nil {
		return false, err
	}

	switch allow {
	case "-1":
		return true, nil
	case "reply":
		return discussion.ParticipantCount <= 1, nil
	}

	// A number of minutes after the discussion was created.
	minutes, err := strconv.Atoi(strings.TrimSpace(allow))
	if err != nil {
		// An unset or unparsable setting permits nothing, which is
		// upstream's default: the permission is off until an
		// administrator picks an option.
		return false, nil //nolint:nilerr // an unparsable setting permits nothing
	}

	return time.Since(discussion.CreatedAt) < time.Duration(minutes)*time.Minute, nil
}

// AllowTagChangeSetting is the setting that governs whether the
// author of a discussion may change its tags.
//
// The name is upstream's.
const AllowTagChangeSetting = "allow_tag_change"

// SettingPinStickyToTop is the setting that governs whether a pinned
// discussion floats to the top of the All Discussions page.
//
// The name is upstream's (`flarum-sticky.pin_sticky_on_all_discussions`),
// and its default is ON. It is defined HERE because the LIST handler reads
// it (`stickyPinned`), and the sticky plugin declares it with the same
// constant — the same arrangement as `AllowTagChangeSetting`, whose reader
// also lives in this package.
const SettingPinStickyToTop = "flarum-sticky.pin_sticky_on_all_discussions"

// SettingString reads a setting's value as a string.
//
// The settings column is a PocketBase JSONField, so the value comes
// back as `types.JSONRaw` (a []byte of JSON). A JSON string decodes to
// the string it holds; a JSON number decodes to its text form, because
// the upstream settings are compared against "10" and "-1" as text.
//
// It is EXPORTED because a plugin's own reader needs it, and a
// reader that only handles `value.(string)` never matches: the stored
// value is raw JSON bytes, so the switch falls through to the
// fallback and the setting reads as UNSET — silently, and in a way
// that looks like the setting was never saved.
func SettingString(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case types.JSONRaw:
		return decodeJSONString([]byte(v))
	case []byte:
		return decodeJSONString(v)
	default:
		return "", false
	}
}

// decodeJSONString decodes a JSON document that holds a string or a
// number.
func decodeJSONString(raw []byte) (string, bool) {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, true
	}

	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return number.String(), true
	}

	return "", false
}

// upstreamSettingDefaults are the settings upstream writes at install
// (framework/core/src/Install/Steps/WriteSettings.php) that the
// forum's POLICIES read.
//
// They are the fallback when the settings table has no row for the key,
// because upstream writes those rows at install and this port starts
// with an empty table. Without the fallback a policy would read an
// absent setting as "unset", and an unset setting permits NOTHING — so
// the author of a discussion could never rename it or edit their post,
// where upstream allows both (its defaults are "10" and "reply").
//
// The values match upstream's: `allow_renaming` is "10" (ten minutes),
// `allow_post_editing` and `allow_hide_own_posts` are "reply" (until
// somebody answers), and the tags extension's `allow_tag_change` is
// "0" ("Never", until an administrator picks an option).
var upstreamSettingDefaults = map[string]string{
	allowRenamingSetting:     "10",
	allowPostEditingSetting:  "reply",
	allowHideOwnPostsSetting: "reply",
	AllowTagChangeSetting:    "0",
}

// settingValue reads a setting, falling back to upstream's installed
// default.
func (s *Server) settingValue(key string) (string, error) {
	fallback, ok := upstreamSettingDefaults[key]
	if !ok {
		fallback = ""
	}

	value, err := s.repo.SettingValue(key, fallback)
	if err != nil {
		return "", err
	}

	setting, ok := SettingString(value)
	if !ok {
		return fallback, nil
	}
	return setting, nil
}

// requireAuth rejects an anonymous caller.
func (s *Server) requireAuth(e *core.RequestEvent) (session.Actor, error) {
	actor := s.actor(e)
	if !actor.IsAuthenticated() {
		return actor, errUnauthenticated("You must be signed in to do that.")
	}
	return actor, nil
}

// pageParams reads the pagination parameters of a request.
//
// The frontend sends `page[offset]` and `page[limit]`.
func pageParams(e *core.RequestEvent) (limit, offset int) {
	limit = DefaultPageSize
	offset = 0

	query := e.Request.URL.Query()
	if raw := query.Get("page[limit]"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value > 0 {
			limit = value
		}
	}
	if raw := query.Get("page[offset]"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 0 {
			offset = value
		}
	}
	if limit > MaxPageSize {
		limit = MaxPageSize
	}
	return limit, offset
}

// writeDocument writes a JSON:API document.
func (*Server) writeDocument(e *core.RequestEvent, doc Document) error {
	e.Response.Header().Set("Content-Type", ContentType)
	return e.JSON(http.StatusOK, doc)
}

// writeDocumentStatus writes a JSON:API document with a status code.
func (*Server) writeDocumentStatus(e *core.RequestEvent, status int, doc Document) error {
	e.Response.Header().Set("Content-Type", ContentType)
	return e.JSON(status, doc)
}

// WriteEmpty answers with a bodyless status.
//
// It is the exported form of [Server.writeEmpty]: a plugin's DELETE
// answers `204` with no body, the way upstream's `DeleteFileController`
// does. A 204 carrying a body is not what upstream sends, and
// `WriteDocument` would serialise the zero Document as `{"data":null}`.
func WriteEmpty(e *core.RequestEvent, status int) error {
	e.Response.WriteHeader(status)
	return nil
}

// writeEmpty answers with a bodyless status.
//
// It is for the admin surface's command endpoints, which upstream
// answers with `new EmptyResponse(204)`. A 204 carrying a body is not
// what upstream sends, and `e.JSON` would serialise the zero Document as
// `{"data":null}`.
func (*Server) writeEmpty(e *core.RequestEvent, status int) error {
	e.Response.WriteHeader(status)
	return nil
}

// notFoundError builds a not-found apiError.
func notFoundError(detail string) *apiError { return errNotFound(detail) }

// errInternal builds an internal apiError.
func errInternal(detail string, err error) *apiError {
	return newAPIError(http.StatusInternalServerError, CodeInternal, detail, err)
}

// unusedGuard keeps the errors import honest for future use.
var _ = errors.New
