package sitemap

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/incurl/riff/pb/flarum/api"
	flarumcore "github.com/incurl/riff/pb/flarum/core"
	"github.com/incurl/riff/pb/flarum/domain"
	"github.com/incurl/riff/pb/flarum/plugin"
)

// resolvePermissions resolves the forum's permission checker.
//
// It is bound by the module before any plugin registers, so a failure here means
// the forum is not assembled the way this plugin expects — and the plugin then
// treats the forum as NOT publicly readable, because publishing a URL a guest
// cannot open is the one mistake a sitemap must not make.
func resolvePermissions(ext *plugin.Extenders) domain.PermissionChecker {
	if ext == nil || ext.Container == nil {
		return nil
	}
	checker, err := flarumcore.Resolve[domain.PermissionChecker](ext.Container)
	if err != nil {
		return nil
	}
	return checker
}

// guestMayViewForum reports whether an anonymous visitor may read the forum.
//
// Every forum resource asks this first. It is deliberately the GUEST's answer
// and not the request's: `api.Can` would answer for whoever called the sitemap,
// and a sitemap is read by crawlers. A signed-in caller must therefore see the
// same document a guest sees, or the build would depend on who warmed the
// cache.
func (p *Plugin) guestMayViewForum(_ core.App) bool {
	if p.permissions == nil {
		// No checker: the plugin cannot prove the forum is public, so it
		// publishes nothing that needs the proof.
		return false
	}

	allowed, err := p.permissions.Can(
		context.Background(),
		domain.Actor{},
		domain.PermissionViewForum,
		api.TypeForum,
		"1",
	)
	if err != nil {
		return false
	}
	return allowed
}
