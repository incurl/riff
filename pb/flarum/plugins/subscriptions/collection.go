package subscriptions

import (
	"github.com/pkg/errors"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/incurl/riff/pb/flarum/repository"
)

// createStatesCollection creates the plugin's state collection.
//
// It is upstream's `discussion_user` table: one row per (discussion, user)
// pair, carrying the SUBSCRIPTION (`follow`, `ignore` or nothing) and the
// READ STATE (`last_read_post_number`).
//
// **THE ROW IS PER (DISCUSSION, USER), NOT PER DISCUSSION.** A subscription
// is the reader's own answer about a discussion, so the pair is the identity
// — and the unique index on it is what makes two concurrent "follow this"
// requests idempotent rather than two rows, of which one would be a
// duplicate the reader never asked for.
//
// The read-state lives in the SAME row because it is the same question: "what
// is this reader's relationship with this discussion". Upstream keeps both
// in `discussion_user` too, and a subscriber's read position is what decides
// whether they are caught up.
//
// The collection is server-only: every read and write goes through the
// plugin's own code, so the rules are open (the plugin decides what a
// caller may see) and the write rules are closed.
func createStatesCollection(app core.App, physical string) error {
	if existing, err := app.FindCollectionByNameOrId(physical); err == nil && existing != nil {
		return nil
	}

	users, err := app.FindCollectionByNameOrId(repository.SharedUsersCollection)
	if err != nil {
		return errors.Wrap(err, "subscriptions: the shared users collection is missing")
	}

	discussions, err := app.FindCollectionByNameOrId(repository.DefaultPrefix + "discussions")
	if err != nil {
		return errors.Wrap(err, "subscriptions: the discussions collection is missing")
	}

	collection := core.NewBaseCollection(physical)
	collection.Fields.Add(&core.RelationField{
		Name:          "discussion",
		CollectionId:  discussions.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	collection.Fields.Add(&core.RelationField{
		Name:          "user",
		CollectionId:  users.Id,
		Required:      true,
		MaxSelect:     1,
		MinSelect:     1,
		CascadeDelete: true,
	})
	collection.Fields.Add(&core.TextField{
		Name: "subscription",
		// Upstream's column is an ENUM of `follow` and `ignore`, both
		// nullable. A TEXT field with the same two values is the same
		// shape, and it keeps the "no subscription" state an ABSENT
		// value rather than a third option — which is what upstream's
		// nullable enum means.
		//
		// **A SELECT FIELD CANNOT BE THE COLUMN.** A PocketBase
		// `SelectField` requires one of its values, so a reader with no
		// subscription could not be stored at all — and "no
		// subscription" is every reader's state before they touch
		// anything.
		//
		// **THE TWO VALUES ARE VALIDATED IN GO, NOT BY THE COLUMN.**
		// That is where upstream validates them too: its setter checks
		// `if (! in_array($subscription, ['follow', 'ignore']))` and
		// falls back to null, so an unrecognised value CLEARS the
		// subscription rather than being refused. The column stores
		// what the write path decided.
		Max: 20,
	})
	collection.Fields.Add(&core.NumberField{
		Name: "last_read_post_number",
	})
	collection.Fields.Add(&core.AutodateField{
		Name:     "created_at",
		OnCreate: true,
	})
	collection.Fields.Add(&core.AutodateField{
		Name:     "updated_at",
		OnCreate: true,
		OnUpdate: true,
	})

	collection.ListRule = types.Pointer("")
	collection.ViewRule = types.Pointer("")
	collection.CreateRule = nil // server-only
	collection.UpdateRule = nil // server-only
	collection.DeleteRule = nil // server-only

	// The pair is the identity: one row per (discussion, user).
	collection.AddIndex("idx_"+physical+"_discussion_user", true, "discussion, user", "")

	return saveCollection(app, collection)
}

// allowNotificationKind widens the notifications collection's `type`
// field so it accepts the subscription kind.
//
// **THE COLLECTION IS THE AUTHORITY ON WHAT A NOTIFICATION MAY BE.** A
// `SelectField` refuses a value it does not allow, so a kind the collection
// does not carry cannot be written at all — and the notification is
// silently lost.
//
// The kind is upstream's `newPost` (`NewPostBlueprint::getType()`), and
// upstream's SPA looks the notification component up by that name.
//
// The step is IDEMPOTENT: a collection that already allows the kind is left
// alone, so re-running it changes nothing.
func allowNotificationKind(app core.App) error {
	collection, err := app.FindCollectionByNameOrId(repository.DefaultPrefix + "notifications")
	if err != nil {
		return errors.Wrap(err, "subscriptions: the forum_notifications collection is missing")
	}

	field, ok := collection.Fields.GetByName("type").(*core.SelectField)
	if !ok {
		return errors.New("subscriptions: the forum_notifications collection has no type field")
	}

	for _, value := range field.Values {
		if value == NotificationType {
			return nil
		}
	}

	field.Values = append(field.Values, NotificationType)
	if err := app.Save(collection); err != nil {
		return errors.Wrap(err, "subscriptions: the notification kinds could not be widened")
	}
	return nil
}

// saveCollection stores the collection, unless it is already there.
//
// The plugin's migration is idempotent by contract, and a collection that
// already exists is left alone — a step that has already been applied is
// skipped, and a step that finds its target already in place succeeds.
func saveCollection(app core.App, collection *core.Collection) error {
	if err := app.Save(collection); err != nil {
		return errors.Wrapf(err, "subscriptions: the collection %q could not be created", collection.Name)
	}
	return nil
}
