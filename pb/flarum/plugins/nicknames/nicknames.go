// Package nicknames is the forum's Nicknames plugin.
//
// It mirrors upstream Flarum's `flarum/nicknames` extension: an account
// carries a NICKNAME, and when the forum's display-name driver is set to
// "nickname" that nickname is the name shown everywhere instead of the
// account's login handle.
//
// The display name is the WHOLE feature: upstream's extension adds a
// column, a driver and a form, and the driver is what makes the column
// visible. A forum that leaves the driver on "username" keeps the
// nickname as a piece of profile data nobody sees — which is why
// upstream's admin page warns when the driver is wrong.
//
// THE COLUMN LIVES ON THE FORUM'S PROFILE TABLE, not on the shared
// `users` collection. Upstream's `users` table IS its profile table; here
// the two are separate (see `docs/design/flarum/shared-users.md`), and
// the shared collection is read-only to the forum. The profile table
// already carries `display_name`, and the nickname IS that column under
// the nickname driver — so no column is added and the two features share
// one field rather than shadowing each other.
package nicknames

import (
	"context"
	"sync/atomic"

	"github.com/incurl/riff/pb/flarum/api"
	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
	"github.com/incurl/riff/pb/flarum/repository"
)

// PluginID is the plugin's id.
const PluginID = "flarum/nicknames"

// Version is the plugin's version.
const Version = "1.0.0"

// The settings the plugin owns.
//
// They are upstream's own keys, so an operator's saved setting carries
// over and the admin form looks it up by the same name.
const (
	// SettingUnique requires nicknames to be unique.
	SettingUnique = "flarum-nicknames.unique"
	// SettingRegex is the pattern a nickname must match.
	SettingRegex = "flarum-nicknames.regex"
	// SettingMin is the shortest a nickname may be.
	SettingMin = "flarum-nicknames.min"
	// SettingMax is the longest a nickname may be.
	SettingMax = "flarum-nicknames.max"
)

// The setting the CORE reads to decide how a display name is derived.
//
// It is upstream's own key (`display_name_driver`), the one the admin
// Basics page writes — so the switch the operator flips is the switch
// this plugin reads.
const settingDisplayNameDriver = "display_name_driver"

// The value that selects this plugin's driver.
const driverNickname = "nickname"

// Plugin is the Nicknames plugin.
type Plugin struct {
	// manifest is the plugin's manifest.
	manifest plugin.Manifest
	// repo is the forum's repository, resolved from the container.
	//
	// The display-name driver reads the operator's setting through it —
	// ONCE per refresh, not once per account.
	repo *repository.Repository
	// enabled reports whether the nickname driver is in force.
	//
	// **IT IS CACHED, AND REFRESHED AT BOOT AND ON EVERY SETTINGS SAVE.**
	// The derivation runs for EVERY account on every listing, so reading
	// the setting there would be a query per account — a page of twenty
	// posts is twenty users and twenty settings reads. The module calls
	// [Plugin.RefreshEnabled] at boot and after a save, so the operator's
	// choice still takes effect without a restart.
	enabled atomic.Bool
}

// New returns the Nicknames plugin.
func New() *Plugin {
	return &Plugin{
		manifest: plugin.Manifest{
			ID:          PluginID,
			Name:        "Nicknames",
			Version:     Version,
			CoreRequire: ">=2.0.0",
			Deps:        []string{},
			BackendKind: plugin.BackendStaticGo,
			Icon: plugin.Icon{
				BackgroundColor: "#ddd",
				Glyph:           "fas fa-user-tag",
			},
		},
	}
}

// Manifest describes the plugin.
func (p *Plugin) Manifest() plugin.Manifest { return p.manifest }

// Boot runs after every plugin has registered.
//
// The driver is installed by the MODULE, not here: the module owns the
// repository, and the driver is installed once for the whole forum.
func (*Plugin) Boot(_ context.Context, _ *plugin.Extenders) error { return nil }

// Shutdown releases the plugin's resources.
func (*Plugin) Shutdown(_ context.Context, _ *plugin.Extenders) error { return nil }

// Register declares the plugin's extenders.
func (p *Plugin) Register(_ context.Context, ext *plugin.Extenders) error {
	// The forum's own repository, so the driver can read the operator's
	// setting without building a second one.
	if repo, err := flarumcore.Resolve[*repository.Repository](ext.Container); err == nil {
		p.repo = repo
	}

	// The forum document carries the driver and the two registration
	// switches, so the frontend knows whether to draw the nickname
	// controls at all. Upstream serves them on the forum resource
	// (`serializeToForum` in `extend.php`).
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeForum,
		Name:     "displayNameDriver",
		Value: func(_ context.Context, _ *plugin.AttributeRequest) (any, error) {
			if !p.enabled.Load() {
				return "username", nil
			}

			return driverNickname, nil
		},
	})
	// The account's own flag: whether this caller may change THIS
	// account's nickname. Upstream's `canEditNickname`
	// (`UserResourceFields`), and the frontend draws the button from it —
	// so the flag and the write path must ask the same question.
	ext.AddAttribute(plugin.AttributeContributor{
		Resource: api.TypeUser,
		Name:     "canEditNickname",
		Value: func(_ context.Context, req *plugin.AttributeRequest) (any, error) {
			return canEditNickname(req), nil
		},
	})

	// THE DISPLAY-NAME DRIVER: the whole extension.
	//
	// Upstream's `Extend\User()->displayNameDriver('nickname', …)`, and
	// the driver is what makes the nickname the name the forum shows. It
	// applies only while the operator has chosen it on the Basics page —
	// upstream's admin page warns when the driver is wrong, and the WRITE
	// is refused while it is off, so a nickname stored invisibly cannot
	// appear as a display name the moment the operator switches it on.
	ext.AddDisplayNameDriver(plugin.DisplayNameDriver{
		ID: driverNickname,
		// The derivation reads the CACHED flag, so it never touches the
		// database; [RefreshEnabled] is what re-reads it.
		Refresh: p.RefreshEnabled,
		Derive:  p.deriveDisplayName,
	})

	// The write side: `PATCH /api/users/{id}` with
	// `data.attributes.nickname`, upstream's own wire format.
	ext.AddAttributeWriter(plugin.AttributeWriter{
		Resource: api.TypeUser,
		Name:     "nickname",
		Write:    writeNickname,
	})

	// The operator's settings, with upstream's own keys and defaults.
	//
	// The DEFAULTS must agree with the readers above: a default the
	// schema and the reader disagree on is a setting the admin portal
	// shows one value for and the forum uses another for.
	ext.AddSettings(plugin.SettingsSchema{
		Fields: []plugin.SettingField{
			{
				Key:     SettingUnique,
				Label:   "Require unique nicknames",
				Type:    "bool",
				Default: false,
			},
			{
				Key:     SettingRegex,
				Label:   "Regular expression for nickname validation",
				Type:    "text",
				Default: "",
			},
			{
				Key:     SettingMin,
				Label:   "Minimum nickname length",
				Type:    "number",
				Default: 1,
			},
			{
				Key:     SettingMax,
				Label:   "Maximum nickname length",
				Type:    "number",
				Default: 150,
			},
		},
	})

	// Upstream's admin page registers this as `user.editOwnNickname`
	// (`flarum-nicknames/js/src/admin/extend.tsx`), and its policy
	// reads it for an account editing its OWN nickname.
	ext.AddPermission(plugin.PermissionHandler{
		Action: domain.PermissionEditOwnNickname,
		Check: func(_ context.Context, _ *plugin.PermissionRequest) error {
			return nil
		},
	})

	ext.AddAsset(plugin.AssetBundle{
		PluginID: PluginID,
		Version:  Version,
		Forum:    "plugins/nicknames/forum.js",
		Admin:    "plugins/nicknames/admin.js",
		CSS:      "plugins/nicknames/style.css",
		// The extension's OWN catalogue.
		Locale: "plugins/nicknames/forum-en.js",
	})

	return nil
}

// RefreshEnabled re-reads the operator's choice.
//
// It is called by the module at boot and after every settings save, which
// is what makes the switch take effect without a restart.
func (p *Plugin) RefreshEnabled() {
	if p.repo == nil {
		p.enabled.Store(false)
		return
	}

	value, err := p.repo.SettingValue(settingDisplayNameDriver, "username")
	if err != nil {
		p.enabled.Store(false)
		return
	}

	name, ok := api.SettingString(value)
	p.enabled.Store(ok && name == driverNickname)
}

// deriveDisplayName is the derivation the driver installs.
//
// It reads the CACHED flag, so it never touches the database: it runs once
// per account, and a listing of twenty posts asks it twenty times.
//
// **WITH THE DRIVER OFF THE NAME IS THE USERNAME**, which is upstream's
// `display_name_driver: username`. The nickname is stored in the same
// column as the account's display-name override, so leaving the override
// in place would keep a nickname visible after the operator switched the
// driver off.
func (p *Plugin) deriveDisplayName(user *domain.User, username string) string {
	if !p.enabled.Load() {
		return username
	}

	return displayName(user, username)
}
