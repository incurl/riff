package plugin

import (
	"context"
	"log/slog"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/domain"
)

// RouteDef declares an HTTP route a plugin owns.
//
// The path is relative to the module's base path, never to the host
// application root: a plugin route is always mounted beneath the forum,
// so it cannot collide with the host's own routes.
type RouteDef struct {
	// Method is the HTTP method, e.g. "GET".
	Method string
	// Path is the route path relative to the module base path, e.g.
	// "/api/acme/bookmarks".
	Path string
	// Handler serves the route.
	Handler RequestHandler
	// Middleware runs before the handler.
	Middleware []RequestHandler
}

// RouteRegistrar mounts routes on a router.
//
// The router handed to a plugin is already scoped to the module's base
// path, so a plugin cannot register a route outside the forum.
type RouteRegistrar interface {
	// RegisterRoute mounts a plugin route.
	RegisterRoute(def RouteDef)
}

// Migration is one forward-only schema or seed step.
//
// Migrations are idempotent: a step that has already been applied is
// skipped, and a step that finds its target already in place succeeds.
type Migration struct {
	// Name identifies the migration within its plugin.
	Name string
	// Up applies the migration.
	Up func(ctx context.Context, app core.App) error
}

// SettingsSchema declares a plugin's admin settings.
//
// The settings are FLAT keys, not groups: a setting's key is the whole
// key it is stored under (`flarum-likes.like_own_post`), which is
// upstream's own spelling — an operator's saved setting carries over,
// and the admin application looks the setting up by that key.
//
// The schema is the SERVER's half of the contract: it names the
// settings the plugin reads and the value each falls back to. The
// admin application's half — the form the setting is edited on — is
// the plugin's frontend bundle, which registers it with
// `Extend.Admin().setting(...)`.
//
// The two halves must agree on the KEY: the server reads the setting
// by it, and the form writes it by it.
type SettingsSchema struct {
	// Fields describes the individual settings.
	Fields []SettingField
}

// SettingField is one configurable value in a plugin's settings.
type SettingField struct {
	// Key is the setting's key, e.g. "flarum-likes.like_own_post".
	//
	// It is the FULL key, not a name within a group: the settings
	// table is a flat key/value store, and upstream's keys are
	// prefixed with the extension's name.
	Key string
	// Label is the human-readable label.
	Label string
	// Type is the input type: "bool", "number" or "text".
	//
	// It is the admin application's own vocabulary
	// (`FormGroup`'s `BooleanSettingTypes` and friends), so the
	// schema and the form that renders it speak the same language.
	Type string
	// Default is the value used when the setting is unset.
	//
	// It is what the server falls back to, so it MUST be the value
	// the plugin's own reader uses. A default here that disagrees
	// with the reader's is a setting the admin portal shows one
	// value for and the forum uses another for.
	Default any
	// Options are the allowed values for a "select" field.
	Options []string
}

// NotificationType is a notification kind a plugin SENDS.
//
// A plugin declares it for the same reason it declares the settings it
// reads: the forum publishes a notification preference for every declared
// kind (`notify_<kind>_<channel>`), and a kind nobody declares is a kind a
// reader cannot switch off. Upstream's equivalent is the notification
// blueprint registered through `Extend\Notification()`
// (`flarum/likes`: `->type(PostLikedBlueprint::class, ['alert'])`), whose
// `Notification::getDefaults()` call produces the same keys.
//
// The kind must be one the `forum_notifications` collection's `type` select
// accepts: the collection refuses a value it does not list, so a kind
// declared here and missing there is a notification write that fails.
type NotificationType struct {
	// Type is the kind stored in the notifications table, e.g. "postLiked".
	Type string
	// Channels are the notification drivers the kind uses, e.g. "alert".
	//
	// Only a channel the forum actually DELIVERS should be listed: the
	// settings page renders a checkbox per (kind, driver) pair and
	// disables the ones the reader has no preference for, so declaring
	// "email" for a kind the forum never emails would show a checkbox
	// that toggles nothing.
	Channels []string
}

// CronTask is a recurring unit of plugin work.
//
// A plugin cannot register one itself: `Boot` receives extenders, not the app,
// and the app is what owns the cron. So the plugin DECLARES the schedule and the
// module installs it on `app.Cron()` while it mounts — the same division the rest
// of this file uses (the plugin declares, the module wires).
//
// PocketBase's cron starts on `OnServe` and stops on `OnBootstrapClear`
// (`core/base.go`), which is why a job lives there rather than in a goroutine of
// the plugin's own: the lifecycle is already correct, including in a test that
// tears the app down mid-run.
//
// The work must be IDEMPOTENT and cheap when there is nothing to do: the cron
// fires on its schedule whatever the instance is doing, and a job that walks the
// database on every tick is a job that costs a large forum real work for nothing.
//
// A PANIC IS RECOVERED BY THE MODULE, not by the task: the scheduler runs a due
// job in a goroutine nobody joins (`routine.FireAndForget`), so a tick that
// lands while the app is shutting down panics on a closed database — and an
// uncaught panic there takes the host process down.
type CronTask struct {
	// ID identifies the job within the plugin. It must be stable: PocketBase
	// keys its jobs by id, and the module prefixes this one with the
	// plugin's flattened id (`fof-sitemap:rebuild`), so the dashboard and the
	// logs name the plugin a schedule belongs to.
	ID string
	// Schedule is a standard five-field cron expression
	// (`"*/10 * * * *"`), the format `app.Cron().Add` parses. A malformed
	// expression fails the MOUNT, which fails the boot with an error naming
	// the plugin — a bad schedule is a programming error, not a runtime one.
	Schedule string
	// Run is the work. It receives the app, so a task reads the collections and
	// settings it needs the same way a handler does.
	Run func(ctx context.Context, app core.App)
}

// AttributeContributor contributes an attribute to a JSON:API resource.
//
// This is how a plugin exposes a field on a core resource without the
// core knowing about the plugin.
type AttributeContributor struct {
	// Resource is the JSON:API resource type, e.g. "posts".
	Resource string
	// Name is the attribute name.
	Name string
	// Visible decides whether the attribute is present at all; nil means
	// always. It is upstream's `Field::visible()`, and an invisible field
	// is ABSENT rather than null.
	Visible func(req *AttributeRequest) bool
	// Value computes the attribute for a record.
	Value func(ctx context.Context, req *AttributeRequest) (any, error)
}

// AttributeRequest is what an attribute contributor receives.
type AttributeRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	ActorID string
	// RecordID is the id of the record the attribute belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// IsAdmin reports whether the actor is an administrator.
	//
	// Upstream gates a field's visibility on the actor
	// (`->visible(fn (object $model, Context $context) =>
	// $context->getActor()->isAdmin())`), which is how the Statistics
	// extension publishes `statisticsEntities` to administrators only.
	IsAdmin bool
	// Can reports whether the actor may perform an action on a subject.
	//
	// It is the forum's permission service, so a plugin's `can*` attribute
	// answers exactly what its own route answers. A plugin that
	// re-implemented the rule would drift from its write path, and the UI
	// would offer a control the endpoint then refuses.
	Can func(action, subjectType, subjectID string) bool
	// CanEditPost reports whether the actor may edit a post, by the
	// forum's OWNERSHIP rule rather than a group permission.
	//
	// The rule is the author-and-window one (or a moderator), and it is NOT
	// the `PermissionEditPost` row: that row is the moderator grant, so
	// asking it refuses the author. A plugin whose flag means "may change
	// this post" needs the ownership answer, and it cannot compute it — the
	// rule reads the forum's settings and the discussion's counters.
	CanEditPost func(postID string) bool
}

// RelationshipContributor contributes a relationship to a JSON:API
// resource.
type RelationshipContributor struct {
	// Resource is the JSON:API resource type the relationship is on.
	Resource string
	// Name is the relationship name.
	Name string
	// Type is the JSON:API type of the related resources, e.g. "users".
	Type string
	// Many reports whether the relationship is to-many.
	Many bool
	// Resolve computes the related resource identifiers.
	Resolve func(ctx context.Context, req *RelationshipRequest) ([]Identifier, error)
}

// RelationshipRequest is what a relationship contributor receives.
type RelationshipRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	ActorID string
	// RecordID is the id of the record the relationship belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// IsAdmin reports whether the actor is an administrator.
	//
	// Upstream gates a field's visibility on the actor
	// (`->visible(fn (object $model, Context $context) =>
	// $context->getActor()->isAdmin())`), which is how the Statistics
	// extension publishes `statisticsEntities` to administrators only.
	IsAdmin bool
	// Can reports whether the actor may perform an action on a subject.
	//
	// It is the forum's permission service, so a plugin's relationship
	// answers exactly what its own route answers. It is the same
	// checker [AttributeRequest] carries: a relationship that filters
	// by what the caller may see needs the same question answered for
	// the same caller.
	Can func(action, subjectType, subjectID string) bool
}

// PostContributor contributes to a post as it is CREATED.
//
// It is the seam for a plugin that owns data hanging off a new post but
// not a column on it — the polls extension's poll. The core knows the
// post exists, the actor who wrote it and the request's attributes; only
// the plugin knows whether one of those attributes carries something it
// must store.
//
// **IT RUNS INSIDE THE POST'S OWN TRANSACTION.** Upstream's
// `SavePollsToDatabase` listens to `Post\Event\Saving` and creates the
// poll in the post's `afterSave` callback, so a poll that cannot be
// written does not leave a post behind. Pre-save is not available here
// (there is no post id yet), and post-commit would be worse — the
// composer would answer 201 for a post whose poll was lost. The module
// passes the TRANSACTION-BOUND app, and a contributor must write through
// it and nothing else.
//
// AttributeWriter is the WRITE side of a plugin-contributed attribute.
//
// It is the counterpart of [AttributeContributor]: that one adds a field to
// a resource, this one consumes a field the client sent alongside it.
//
// **UPSTREAM'S SUBSCRIPTIONS EXTENSION NEEDS THIS EXACTLY.** Upstream has
// NO route for the subscription: the whole write path is
// `PATCH /api/discussions/{id}` with `data.attributes.subscription`, and
// the frontend calls it with `discussion.save({ subscription: 'follow' })`.
// A plugin route would diverge from upstream's wire format, and upstream's
// own integration tests exercise the PATCH.
//
// The core does not know which attributes are writable — that is the
// extension's business — so a plugin declares it here and the core calls
// it when a request carries the attribute.
//
// **A WRITER THAT IS NOT CALLED IS A CONTROL THAT CHANGES NOTHING.** The
// core calls the writers of the resource type the request acts on, and
// only for the attributes the request actually carried: a PATCH with no
// attributes leaves every writable attribute alone.
type AttributeWriter struct {
	// Resource is the JSON:API resource type, e.g. "discussions".
	Resource string
	// Name is the attribute name.
	Name string
	// Write applies the attribute's value to the record.
	//
	// It returns an error when the value cannot be honoured, and the
	// request is refused rather than answering 200 for a write that
	// was silently dropped.
	Write func(ctx context.Context, req *AttributeWriteRequest) error
}

// AttributeWriteRequest is what an attribute writer receives.
type AttributeWriteRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	//
	// It is the READER's own state that is written: upstream's setter
	// takes `$context->getActor()` and writes `$discussion->stateFor(
	// $actor)`, so a subscription is always the caller's own.
	ActorID string
	// RecordID is the id of the record the attribute belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// Value is the value the client sent.
	//
	// It is `any`, because the client sent JSON: an attribute may be a
	// string, a number, a boolean or null, and the plugin decides what
	// its own attribute means. A null is NOT the same as an absent
	// attribute: upstream's nullable attribute is cleared by an explicit
	// null, and left alone by an absent one.
	Value any
	// Creating reports whether the record is being created.
	Creating bool
}

// The counterpart of [AttributeContributor]: that one ADDS a field to a
// resource, this one consumes a field the client sent alongside it.
type PostContributor struct {
	// PluginID is the owning plugin.
	PluginID string
	// Contribute applies the plugin's own part of the creation.
	//
	// It returns an error when the payload cannot be honoured, and the
	// whole creation is rolled back. A contributor that has nothing to
	// do — the request carries no payload for it — returns nil.
	Contribute func(ctx context.Context, req *PostContribution) error
}

// PostContribution is what a [PostContributor] receives.
type PostContribution struct {
	// Event is the request being served.
	//
	// It is what the plugin's permission checks take (`api.Can`), and
	// it is the same event the handler is serving: the contributor runs
	// synchronously, inside the transaction.
	Event *core.RequestEvent
	// App is the TRANSACTION-BOUND app. Every write goes through it.
	App core.App
	// ActorID is the id of the account creating the post.
	ActorID string
	// DiscussionID is the discussion the post belongs to.
	DiscussionID string
	// PostID is the post that was just written, inside [App].
	PostID string
	// Attributes is the request's `data.attributes`, verbatim.
	//
	// Upstream carries the poll there (`attributes.poll`), which is why
	// the whole map travels rather than one named field: the seam is
	// generic, and a plugin reads its own key.
	Attributes map[string]any
	// Can reports whether the actor may perform an action on a subject.
	//
	// A contributor is reached from a CORE route, and those never put
	// the API server in the request context (only plugin routes do), so
	// `api.Can(e, …)` answers "the forum is not available" here. The
	// handler builds this from the actor it already resolved — BEFORE the
	// transaction, because resolving inside it deadlocks a personal access
	// token's `last_used_at` write against the transaction's lock.
	Can func(action, subjectType, subjectID string) bool
}

// RelationshipWriter contributes the WRITE side of a relationship.
//
// Upstream's JSON:API lets a client set a relationship by saving the
// resource with it: `discussion.save({ relationships: { tags } })`. The
// core does not know which relationships are writable — that is the
// extension's business — so a plugin declares the write side here and
// the core calls it when a request carries the relationship.
//
// It is the counterpart of [RelationshipContributor], which contributes
// the READ side.
type RelationshipWriter struct {
	// Resource is the JSON:API resource type, e.g. "discussions".
	Resource string
	// Name is the relationship name, e.g. "tags".
	Name string
	// Write applies the relationship's identifiers to the record.
	//
	// The identifiers are the resource ids the client named. The
	// contributor decides what to do with them: the core does not know
	// whether a relationship is a set of links, a single foreign key
	// or something else.
	//
	// It returns an error when the relationship cannot be applied, and
	// the core turns that into a validation failure.
	Write func(ctx context.Context, req *RelationshipWriteRequest) error
}

// RelationshipWriteRequest is what a relationship writer receives.
type RelationshipWriteRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	ActorID string
	// RecordID is the id of the record the relationship belongs to.
	RecordID string
	// Type is the JSON:API resource type.
	Type string
	// IDs are the related resource ids the client named.
	IDs []string
	// Creating reports whether the record is being created.
	Creating bool
	// Can reports whether the actor may perform an action on a subject.
	Can func(action, subjectType, subjectID string) bool
	// CanScoped reports whether the actor may perform an action on the
	// subject ALONE — the subject's own rules answer the question and
	// the global grant is not consulted.
	//
	// It is what a RESTRICTED tag asks: upstream's `TagPolicy` returns
	// the scoped answer alone for a restricted tag, because upstream's
	// `User::hasPermission` is an EXACT match against the group's
	// permission rows. A tag that inherited the global grant would
	// restrict nobody.
	//
	// It is nil when the forum does not provide one, and a plugin must
	// then fall back to [RelationshipWriterRequest.Can].
	CanScoped func(action, subjectType, subjectID string) bool
}

// ResourceSerializer renders a plugin-owned JSON:API resource.
//
// This is upstream's `Extend\ApiResource`, and it is the extension point
// a plugin needs when it owns a resource TYPE of its own — the polls
// extension's `polls`, `poll_options` and `poll_votes`.
//
// Without it the forum's `included` array cannot carry a plugin's
// resource, and a relationship to it resolves to `undefined` in the
// frontend. The frontend reads a relation out of the STORE, not out of
// the identifier:
//
//	static hasMany(name) {
//	  const data = this.data.relationships?.[name]?.data;
//	  if (data) return data.map((d) => this.store.getById(d.type, d.id));
//	}
//
// and the store is filled from `payload.included`. So the RELATED
// RESOURCE has to travel with the response, or the relation reads as
// absent — the poll is in the database, the post carries the
// relationship, and the UI shows nothing, with no error anywhere.
type ResourceSerializer struct {
	// Type is the JSON:API resource type, e.g. "polls".
	Type string
	// Render renders one resource by id.
	//
	// It returns nil when the resource does not exist or the caller may
	// not see it: a missing resource is simply ABSENT from the
	// `included` array, which is not a failed request.
	Render func(ctx context.Context, req *ResourceRequest) (*Resource, error)
}

// ResourceRequest is what a resource serializer receives.
type ResourceRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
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
	// It is what a RESTRICTED tag asks. It is nil when the forum does
	// not provide one, and a plugin must then fall back to
	// [ResourceRequest.Can].
	CanScoped func(action, subjectType, subjectID string) bool
}

// Resource is a plugin-rendered JSON:API resource.
//
// It is the plugin package's own narrow view of a resource, so the
// plugin package does not depend on the API package — the two are
// siblings, and the dependency would point the wrong way. The module
// adapts it onto the API server's own type.
type Resource struct {
	// Type is the JSON:API resource type, e.g. "polls".
	Type string
	// ID is the resource's id.
	ID string
	// Attributes are the resource's fields.
	Attributes map[string]any
	// Relationships are the resource's related resources.
	//
	// A relation's `Data` is either an [Identifier], a list of them, or
	// nil — the same shapes the API package uses.
	Relationships map[string]Relationship
}

// Relationship is a JSON:API relationship object.
type Relationship struct {
	// Data holds the related resource identifier(s).
	Data any
}

// DefaultIncludeContributor declares a resource type's default include
// paths.
//
// It is upstream's `addDefaultInclude`: the polls extension adds
// `['polls', 'polls.options', 'polls.myVotes', 'polls.myVotes.option']`
// to the POST resource, so a post's poll arrives with its options and
// with the reader's own votes.
//
// The paths are DOTTED chains, exactly as upstream spells them, and the
// forum's `included` walk follows every hop.
type DefaultIncludeContributor struct {
	// Resource is the JSON:API resource type, e.g. "posts".
	Resource string
	// Paths are the include chains, e.g. "polls.options".
	Paths []string
}

// Identifier is a JSON:API resource identifier.
type Identifier struct {
	// Type is the JSON:API resource type.
	Type string
	// ID is the resource's id.
	ID string
}

// PermissionHandler is an access-check handler a plugin registers.
//
// It answers whether an actor may perform an action on a subject. A
// handler that returns nil has no opinion and the next handler decides;
// returning a non-nil error denies the action.
type PermissionHandler struct {
	// Action is the permission key, e.g. "likePost".
	Action string
	// Check answers the access question.
	Check func(ctx context.Context, req *PermissionRequest) error
}

// PermissionRequest is what a permission handler receives.
type PermissionRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	ActorID string
	// SubjectType is the kind of resource the action targets, e.g.
	// "posts".
	SubjectType string
	// SubjectID is the id of the targeted resource.
	SubjectID string
}

// ListFilterContributor declares a plugin's own listing filter.
//
// It is upstream's `Extend\SearchDriver(...)->addFilter(...)`: the
// subscriptions extension adds `filter[subscription]` to the discussion
// searcher, and the searcher turns it into a clause over the extension's
// OWN table.
//
// The core does not know which filters exist — that is the extension's
// business — so a plugin declares one here and the core asks it for a
// clause when the request carries the filter.
//
// **THE CLAUSE IS A CLAUSE, NOT A POST-FILTER.** A post-filter only ever
// sees the page that was already fetched, and the COUNT query — which
// cannot see the page at all — would report the unfiltered total. The
// rows, their count and the pagination offsets have to agree.
//
// The contributor returns nil when the request carries no such filter:
// the listing is then the core's listing, unchanged.
type ListFilterContributor struct {
	// Resource is the JSON:API resource type the filter applies to,
	// e.g. "discussions".
	Resource string
	// Name is the filter's name, e.g. "subscription".
	//
	// It is the name the request carries it under — the core reads
	// `filter[subscription]` and `filter[-subscription]` for a filter
	// named `subscription`.
	Name string
	// Clause builds the filter's clause.
	//
	// It returns nil when the request carries no such filter, and an
	// error when the request carries one the plugin cannot honour.
	Clause func(ctx context.Context, req *ListFilterRequest) (dbx.Expression, error)
}

// ListFilterRequest is what a list filter contributor receives.
type ListFilterRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	ActorID string
	// Values are the filter's values, as the request carried them.
	//
	// A filter may arrive more than once (`filter[tag]=a&filter[tag]=b`),
	// and each occurrence is one value.
	Values []string
	// Negated reports whether the request carried the NEGATED spelling
	// (`filter[-subscription]`).
	Negated bool
}

// ListMutatorContributor declares a plugin's change to the UNFILTERED
// listing.
//
// It is upstream's `Extend\SearchDriver(...)->addMutator(...)`: the
// subscriptions extension's `HideIgnoredFromAllDiscussionsPage` drops the
// discussions the reader has ignored, and it does so ONLY on the
// all-discussions page — once any filter is in play, the reader is asking
// for something specific and the mutator steps aside.
//
// The core does not know which mutators exist — that is the extension's
// business — so a plugin declares one here and the core asks it for a
// clause when the listing is unfiltered.
//
// **THE CORE DECIDES WHEN THE LISTING IS UNFILTERED.** The mutator does
// not get to decide: a plugin that dropped the ignored discussions from
// a FILTERED listing would hide a discussion the reader asked for by
// name.
type ListMutatorContributor struct {
	// Resource is the JSON:API resource type the mutator applies to,
	// e.g. "discussions".
	Resource string
	// Mutate builds the mutator's clause.
	//
	// It returns nil when the mutator has nothing to say, which is the
	// ordinary case.
	Mutate func(ctx context.Context, req *ListMutatorRequest) (dbx.Expression, error)
}

// ListMutatorRequest is what a list mutator receives.
type ListMutatorRequest struct {
	// App is the PocketBase app.
	App core.App
	// ActorID is the id of the acting user, empty for anonymous.
	ActorID string
}

// Extenders is the accumulator a plugin registers into.
//
// It is the Go equivalent of Flarum's extender objects: each method
// corresponds to one extender area, and a plugin calls the ones it needs.
type Extenders struct {
	// Container is the DI container. A plugin binds or overrides a
	// service through it.
	Container *flarumcore.Container
	// Bus is the event bus. A plugin subscribes to events through it.
	Bus *flarumcore.EventBus
	// Logger is the plugin logger.
	Logger *slog.Logger
	// Registry resolves logical model names to physical collections.
	Registry NameResolver

	// routes collects the plugin's route declarations.
	routes []RouteDef
	// migrations collects the plugin's migrations.
	migrations []Migration
	// settings collects the plugin's settings schemas.
	settings []SettingsSchema
	// attributes collects the plugin's attribute contributions.
	attributes []AttributeContributor
	// attributeWriters collects the plugin's attribute WRITE
	// contributions.
	attributeWriters []AttributeWriter
	// displayNameDriver is the plugin's display-name derivation.
	displayNameDriver *DisplayNameDriver
	// listFilters collects the plugin's listing filters.
	listFilters []ListFilterContributor
	// listMutators collects the plugin's changes to the UNFILTERED
	// listing.
	listMutators []ListMutatorContributor
	// relationships collects the plugin's relationship contributions.
	relationships []RelationshipContributor
	// relationshipWriters collects the plugin's relationship write
	// contributions.
	relationshipWriters []RelationshipWriter
	// postContributors collects the plugins' post-creation
	// contributions.
	postContributors []PostContributor
	// resourceSerializers collects the plugin's own resource types.
	resourceSerializers []ResourceSerializer
	// defaultIncludes collects the plugin's default include paths.
	defaultIncludes []DefaultIncludeContributor
	// permissions collects the plugin's permission handlers.
	permissions []PermissionHandler
	// assets collects the plugin's frontend asset declarations.
	assets []AssetBundle
	// locales collects the plugin's language-pack declarations.
	locales []LocaleBundle
	// notificationTypes collects the notification kinds the plugins send.
	notificationTypes []NotificationType
	// crons collects the recurring tasks the module installs on the app's
	// cron while it mounts.
	crons []CronTask
}

// NameResolver resolves logical model names to physical collection names.
//
// It is the plugin package's view of the repository registry, kept as an
// interface so the plugin package does not depend on the repository
// package.
type NameResolver interface {
	// Physical returns the physical collection name for a logical name.
	Physical(logical string) string
	// ExtensionPhysical returns the physical collection name for a
	// plugin-owned entity.
	ExtensionPhysical(pluginID, entity string) string
}

// AssetBundle is a plugin's frontend asset declaration.
//
// The bundle files are served by the Go backend under the forum asset
// prefix; the SPA loads them in dependency order.
type AssetBundle struct {
	// PluginID is the owning plugin.
	PluginID string
	// Forum is the forum-app bundle path, relative to the asset root.
	Forum string
	// Admin is the admin-app bundle path, relative to the asset root.
	Admin string
	// CSS is the stylesheet path, relative to the asset root.
	CSS string
	// Locale is the extension's OWN catalogue, relative to the asset
	// root.
	//
	// It is the extension's English strings, compiled into the same
	// `app.translator.addTranslations(…)` script the locale bundles
	// use. It is loaded BEFORE the active locale's catalogue, because a
	// translation is an OVERRIDE: the locale's own copy of a key has to
	// be added last.
	//
	// An extension that ships no catalogue leaves it empty, and nothing
	// is loaded for it.
	Locale string
	// Version is the plugin version, used for cache busting.
	Version string
}

// LocaleBundle is a plugin's language-pack declaration.
//
// A language pack is a catalogue, not a code bundle: the SPA loads exactly
// one locale bundle per frontend (the active locale's), and that bundle
// carries the core's translations for that language as well as the
// extensions'. So a pack declares only the files it adds to the
// `forum-<code>.js` / `admin-<code>.js` pair.
//
// It mirrors the `extra.flarum-locale` block of an upstream language
// pack's composer.json, which is what tells Flarum the extension provides
// a locale rather than code.
type LocaleBundle struct {
	// PluginID is the owning plugin.
	PluginID string
	// Code is the locale code, e.g. "zh-Hans". It is what the host passes
	// as the active locale and what the asset name carries.
	Code string
	// Title is the locale's name in its own language, e.g. "简体中文". It
	// is what the frontend's locale list shows.
	Title string
	// Forum is the forum-app locale bundle, relative to the asset root.
	Forum string
	// Admin is the admin-app locale bundle, relative to the asset root.
	Admin string
	// Version is the plugin version, used for cache busting.
	Version string
}

// NewExtenders returns an empty extender accumulator.
func NewExtenders() *Extenders {
	return &Extenders{
		Container: flarumcore.NewContainer(),
		Bus:       flarumcore.NewEventBus(nil),
	}
}

// AddRoute declares an HTTP route.
//
// The path is relative to the module base path.
func (e *Extenders) AddRoute(def RouteDef) {
	e.routes = append(e.routes, def)
}

// AddMigration declares a migration step.
func (e *Extenders) AddMigration(m Migration) {
	e.migrations = append(e.migrations, m)
}

// AddSettings declares a settings schema.
func (e *Extenders) AddSettings(schema SettingsSchema) {
	e.settings = append(e.settings, schema)
}

// AddAttribute declares an attribute contribution.
func (e *Extenders) AddAttribute(contributor AttributeContributor) {
	e.attributes = append(e.attributes, contributor)
}

// DisplayNameDriver is a plugin's display-name derivation.
//
// It is upstream's `Extend\User()->displayNameDriver($id, $driver)`: an
// extension that owns a name — upstream's `flarum/nicknames` owns the
// NICKNAME — registers a driver that derives the name the forum shows.
//
// The driver is asked whether it is ENABLED, because a driver that does
// not apply must not derive anything: the core's own derivation (the
// account's display-name override, or its username) stands.
type DisplayNameDriver struct {
	// ID is the driver's name, upstream's own spelling ("nickname").
	ID string
	// Refresh re-reads the state the driver applies.
	//
	// The module calls it at boot and after every settings write, which is
	// what makes a switch take effect without a restart. A driver with no
	// cache leaves it nil.
	Refresh func()
	// Derive computes the display name for an account.
	//
	// It receives the account — whose DisplayName is the account's own
	// override — and the username, so the driver can choose between
	// them.
	Derive func(user *domain.User, username string) string
}

// AddDisplayNameDriver declares a plugin's display-name derivation.
//
// Only ONE driver is in force at a time: the display name is derived the
// same way for every account, so a second driver would silently
// shadow the first.
func (e *Extenders) AddDisplayNameDriver(driver DisplayNameDriver) {
	e.displayNameDriver = &driver
}

// DisplayNameDrivers returns the declared display-name derivations.
func (e *Extenders) DisplayNameDrivers() []DisplayNameDriver {
	if e.displayNameDriver == nil {
		return nil
	}

	return []DisplayNameDriver{*e.displayNameDriver}
}

// AddAttributeWriter declares the write side of an attribute contribution.
//
// It is the write half of [AddAttribute], and it exists because some
// attributes are WRITABLE: upstream's subscriptions extension sets the
// subscription through the discussion resource's own PATCH, with no route
// of its own.
func (e *Extenders) AddAttributeWriter(writer AttributeWriter) {
	e.attributeWriters = append(e.attributeWriters, writer)
}

// AddListFilter declares a plugin's own listing filter.
//
// It is upstream's `Extend\SearchDriver(...)->addFilter(...)`: the
// subscriptions extension's `filter[subscription]` is a clause over the
// extension's own table, and the core does not know that table.
func (e *Extenders) AddListFilter(filter ListFilterContributor) {
	e.listFilters = append(e.listFilters, filter)
}

// AddListMutator declares a plugin's change to the UNFILTERED listing.
//
// It is upstream's `Extend\SearchDriver(...)->addMutator(...)`: the
// subscriptions extension's `HideIgnoredFromAllDiscussionsPage` drops the
// discussions the reader has ignored from the all-discussions page.
func (e *Extenders) AddListMutator(mutator ListMutatorContributor) {
	e.listMutators = append(e.listMutators, mutator)
}

// AddRelationship declares a relationship contribution.
func (e *Extenders) AddRelationship(contributor RelationshipContributor) {
	e.relationships = append(e.relationships, contributor)
}

// AddRelationshipWriter declares the write side of a relationship.
func (e *Extenders) AddRelationshipWriter(writer RelationshipWriter) {
	e.relationshipWriters = append(e.relationshipWriters, writer)
}

// AddPostContributor declares a contribution to a post as it is created.
//
// It is the seam a plugin uses to store something the client sent
// alongside the post — the polls extension's `attributes.poll`. The
// contributor runs inside the post's transaction.
func (e *Extenders) AddPostContributor(contributor PostContributor) {
	e.postContributors = append(e.postContributors, contributor)
}

// AddResourceSerializer declares a plugin-owned JSON:API resource type.
//
// It is the extension point a plugin needs when it ships resources of
// its own, so the forum's `included` array can carry them.
func (e *Extenders) AddResourceSerializer(serializer ResourceSerializer) {
	e.resourceSerializers = append(e.resourceSerializers, serializer)
}

// AddDefaultInclude declares a resource type's default include paths.
//
// It is upstream's `addDefaultInclude`.
func (e *Extenders) AddDefaultInclude(contributor DefaultIncludeContributor) {
	e.defaultIncludes = append(e.defaultIncludes, contributor)
}

// AddPermission declares a permission handler.
func (e *Extenders) AddPermission(handler PermissionHandler) {
	e.permissions = append(e.permissions, handler)
}

// AddAsset declares a frontend asset bundle.
func (e *Extenders) AddAsset(bundle AssetBundle) {
	e.assets = append(e.assets, bundle)
}

// AddLocale declares a language pack.
func (e *Extenders) AddLocale(bundle LocaleBundle) {
	e.locales = append(e.locales, bundle)
}

// AddNotificationType declares a notification kind the plugin sends.
func (e *Extenders) AddNotificationType(notificationType NotificationType) {
	e.notificationTypes = append(e.notificationTypes, notificationType)
}

// AddCron declares a recurring task.
//
// The module installs it on `app.Cron()` when it mounts, because the app is what
// owns the cron and a plugin never sees it.
func (e *Extenders) AddCron(task CronTask) {
	e.crons = append(e.crons, task)
}

// Routes returns the declared routes.
func (e *Extenders) Routes() []RouteDef { return e.routes }

// Migrations returns the declared migrations.
func (e *Extenders) Migrations() []Migration { return e.migrations }

// Settings returns the declared settings schemas.
func (e *Extenders) Settings() []SettingsSchema { return e.settings }

// Attributes returns the declared attribute contributions.
func (e *Extenders) Attributes() []AttributeContributor { return e.attributes }

// AttributeWriters returns the declared attribute write contributions.
func (e *Extenders) AttributeWriters() []AttributeWriter { return e.attributeWriters }

// ListFilters returns the declared listing filters.
func (e *Extenders) ListFilters() []ListFilterContributor { return e.listFilters }

// ListMutators returns the declared changes to the unfiltered listing.
func (e *Extenders) ListMutators() []ListMutatorContributor { return e.listMutators }

// Relationships returns the declared relationship contributions.
func (e *Extenders) Relationships() []RelationshipContributor { return e.relationships }

// RelationshipWriters returns the declared relationship write
// contributions.
func (e *Extenders) RelationshipWriters() []RelationshipWriter { return e.relationshipWriters }

// PostContributors returns the declared post-creation contributions.
func (e *Extenders) PostContributors() []PostContributor { return e.postContributors }

// ResourceSerializers returns the declared resource serializers.
func (e *Extenders) ResourceSerializers() []ResourceSerializer { return e.resourceSerializers }

// DefaultIncludes returns the declared default include paths.
func (e *Extenders) DefaultIncludes() []DefaultIncludeContributor { return e.defaultIncludes }

// Permissions returns the declared permission handlers.
func (e *Extenders) Permissions() []PermissionHandler { return e.permissions }

// Assets returns the declared asset bundles.
func (e *Extenders) Assets() []AssetBundle { return e.assets }

// Locales returns the declared language packs.
func (e *Extenders) Locales() []LocaleBundle { return e.locales }

// NotificationTypes returns the declared notification kinds.
func (e *Extenders) NotificationTypes() []NotificationType { return e.notificationTypes }

// CronTasks returns the declared recurring tasks.
func (e *Extenders) CronTasks() []CronTask { return e.crons }

// Migrate runs a plugin's migrations.
//
// Each step is recorded per plugin so a step runs once. A step that has
// already been applied is skipped; a step that fails aborts the run with
// an error naming the plugin and the step.
//
// The applied-version bookkeeping lives in the forum's plugin_migrations
// collection, which is why this takes the app rather than a store.
func (e *Extenders) Migrate(ctx context.Context, app core.App, pluginID string, record func(ctx context.Context, pluginID, name string) error) error {
	for _, migration := range e.migrations {
		if migration.Up == nil {
			continue
		}
		if err := migration.Up(ctx, app); err != nil {
			return err
		}
		if record != nil {
			if err := record(ctx, pluginID, migration.Name); err != nil {
				return err
			}
		}
	}
	return nil
}
