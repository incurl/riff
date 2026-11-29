package sitemap

import (
	"net/url"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// The resources' priorities and levels, which are upstream's.
const (
	priorityStatic     = 0.3
	priorityDiscussion = 0.9
	priorityTag        = 0.5
	priorityUser       = 0.5

	// frequencyDaily is the static `<changefreq>` every resource falls back
	// to when the operator did not ask for the dynamic one.
	frequencyDaily = "daily"
)

// pageSize is how many records one query reads.
//
// The build streams the forum through the callback, so this bounds memory
// rather than the result: a set is only rendered once it is full.
const pageSize = 500

// site is where a build is published.
//
// Both halves come from the REQUEST (and from `RIFF_INSTANCE_URL` when the
// deployment declares one), because a sitemap is a list of ABSOLUTE URLs and
// the only URL that is certainly reachable is the one the crawler used. A
// cached build therefore embeds the origin it was built behind: build through
// the public entry point, which is what a crawler does anyway.
type site struct {
	// origin is "scheme://host[:port]", no trailing slash.
	origin string
	// basePath is the forum's mount path, "" or "/forum".
	basePath string
}

// absolute renders one forum-relative path as an absolute URL.
func (s site) absolute(path string) string {
	return s.origin + s.basePath + path
}

// snapshot is one generated sitemap: the index and its sets.
type snapshot struct {
	// builtAt is when the snapshot was generated.
	builtAt time.Time
	// site is where this build was published.
	//
	// It is carried because the periodic rebuild has no request to ask: the
	// cron fires on its own, and a sitemap is made of ABSOLUTE URLs, so the
	// refresh has to know the origin and the mount path the last build used.
	// The origin does not change between builds of one deployment, and a
	// deployment that moves has its next first request to rebuild anyway.
	site site
	// index is the sitemap index document.
	index []byte
	// sets are the urlset documents the index names, in order.
	sets [][]byte
}

// build generates the snapshot.
//
// It walks the resources in upstream's order — static URLs, discussions, tags,
// users — and flushes a set every [setLimit] URLs, so a forum larger than one
// file is split rather than truncated (the protocol's cap, and the reason the
// index exists).
func (p *Plugin) build(app core.App, where site, set settings) (*snapshot, error) {
	builtAt := p.now()

	var (
		sets    [][]byte
		current = make([]urlEntry, 0, pageSize)
	)

	flush := func() {
		if len(current) == 0 {
			return
		}
		// The bytes are produced before the slice is reused: `renderURLSet`
		// copies into a fresh buffer, so zeroing the length afterwards is
		// safe and keeps the allocation count down.
		sets = append(sets, renderURLSet(current, set))
		current = current[:0]
	}

	add := func(entry urlEntry) {
		current = append(current, entry)
		if len(current) >= setLimit {
			flush()
		}
	}

	if err := p.walk(app, where, set, add); err != nil {
		return nil, err
	}
	flush()

	return &snapshot{
		builtAt: builtAt,
		site:    where,
		index:   renderIndex(len(sets), where.absolute("/sitemap"), builtAt),
		sets:    sets,
	}, nil
}

// walk visits every resource, in order.
//
// The guest question is asked ONCE: whether an anonymous visitor may read the
// forum decides whether any forum content is publishable at all, and asking it
// per resource would be the same query four times for the same answer.
func (p *Plugin) walk(app core.App, where site, set settings, add func(urlEntry)) error {
	tagsAvailable := p.tagsAvailable(app)

	p.staticURLs(app, where, set, tagsAvailable, add)

	if !p.guestMayViewForum(app) {
		// A private forum publishes nothing but its front door: a sitemap is
		// handed to a crawler that has no account, and listing slugs it
		// cannot open would be a leak, not an optimisation.
		return nil
	}

	if err := p.discussionURLs(app, where, set, add); err != nil {
		return err
	}

	if tagsAvailable && !set.excludeTags {
		if err := p.tagURLs(app, where, set, add); err != nil {
			return err
		}
	}

	if !set.excludeUsers {
		if err := p.userURLs(app, where, set, add); err != nil {
			return err
		}
	}

	return nil
}

// tagsAvailable reports whether the tags extension's collection exists.
//
// It is upstream's `ExtensionManager::isEnabled('flarum-tags')` asked of the
// data this port actually has: the plugin's collection is created by its
// migration, so a forum without tags has no such collection.
func (p *Plugin) tagsAvailable(app core.App) bool {
	if p.tags == "" {
		return false
	}
	collection, err := app.FindCollectionByNameOrId(p.tags)
	return err == nil && collection != nil
}

// staticURLs appends the forum index (and the tags index when there is one).
//
// The index's `<lastmod>` is the newest guest-visible activity, which is what
// upstream does when the forum's default route is `/all` — the only case where
// the index itself is a list of discussions. Under another default route the
// index is not the discussion list, and claiming a modification time for it
// would be a lie a crawler acts on.
func (p *Plugin) staticURLs(app core.App, where site, set settings, tagsAvailable bool, add func(urlEntry)) {
	add(urlEntry{
		loc:        where.absolute("/"),
		changeFreq: frequencyDaily,
		priority:   priorityString(priorityStatic),
		lastMod:    p.latestActivity(app),
	})

	if tagsAvailable && !set.excludeTags {
		add(urlEntry{
			loc:        where.absolute("/tags"),
			changeFreq: frequencyDaily,
			priority:   priorityString(priorityStatic),
		})
	}
}

// latestActivity returns the newest guest-visible discussion activity, or the
// zero time when the forum has none.
func (p *Plugin) latestActivity(app core.App) time.Time {
	records, err := app.FindRecordsByFilter(p.discussions, visibleDiscussionsFilter, "-last_posted_at", 1, 0)
	if err != nil || len(records) == 0 {
		return time.Time{}
	}
	return p.lastPosted(records[0])
}

// visibleDiscussionsFilter is the guest's view of the discussion table.
//
// Hiding a discussion sets `state = "hidden"` (the API's hide mutation writes it
// together with `hidden_at`), and the repository's own listing excludes exactly
// that value — so this is the same question the discussion list asks, not a
// second opinion about it. `forum_posts` carries an `is_hidden` COLUMN instead;
// the two are different fields on different collections, and reading the wrong
// one silently matches every row.
const visibleDiscussionsFilter = `state != "hidden"`

// discussionURLs appends the guest-visible discussions.
//
// A discussion's URL carries its slug (`/d/{id}-{title}`), which the frontend
// navigates by.
func (p *Plugin) discussionURLs(app core.App, where site, set settings, add func(urlEntry)) error {
	_ = set
	now := p.now()

	return p.each(app, p.discussions, visibleDiscussionsFilter, func(record *core.Record) {
		slug := strings.TrimSpace(record.GetString("slug"))
		if slug == "" {
			return
		}

		last := p.lastPosted(record)
		frequency := frequencyDaily
		if !last.IsZero() {
			frequency = discussionChangeFrequency(now.Sub(last))
		}

		add(urlEntry{
			loc:        where.absolute("/d/" + url.PathEscape(slug)),
			lastMod:    last,
			changeFreq: frequency,
			priority:   priorityString(priorityDiscussion),
		})
	})
}

// tagURLs appends the tags worth indexing.
//
// Two exclusions, and both are upstream's:
//
//   - the "soft 404" threshold (`discussion_count > minimum_item_threshold`),
//     which keeps a forum from advertising tag pages with nothing on them;
//   - a tag is only listed when a GUEST can open it, which is why a
//     restricted tag is skipped: its page asks for a scoped permission a
//     crawler does not hold.
//
// A hidden tag IS listed: hidden means "not in the all-discussions page", not
// "private", and upstream lists them for the same reason.
func (p *Plugin) tagURLs(app core.App, where site, set settings, add func(urlEntry)) error {
	now := p.now()
	filter := "discussion_count > {:threshold} && is_restricted = false"

	return p.eachWithFilter(app, p.tags, filter, map[string]any{"threshold": set.tagThreshold}, func(record *core.Record) {
		slug := strings.TrimSpace(record.GetString("slug"))
		if slug == "" {
			return
		}

		last := p.lastPosted(record)
		frequency := frequencyDaily
		if !last.IsZero() {
			frequency = discussionChangeFrequency(now.Sub(last))
		}

		add(urlEntry{
			loc:        where.absolute("/t/" + url.PathEscape(slug)),
			lastMod:    last,
			changeFreq: frequency,
			priority:   priorityString(priorityTag),
		})
	})
}

// userURLs appends the accounts worth indexing.
//
// The threshold is upstream's comment count, and this port has to COUNT it: the
// shared `users` collection carries no `comment_count` column (Flarum's user
// does), so the counts come from one grouped query over the posts table rather
// than from the row. Paging the accounts and joining against that map keeps the
// cost linear in accounts, not in posts × accounts.
func (p *Plugin) userURLs(app core.App, where site, set settings, add func(urlEntry)) error {
	counts, err := p.commentCounts(app)
	if err != nil {
		return err
	}

	now := p.now()

	return p.each(app, p.users, "", func(record *core.Record) {
		if counts[record.Id] <= set.userThreshold {
			return
		}

		username := strings.TrimSpace(record.GetString("username"))
		if username == "" {
			return
		}

		// Upstream returns no `<lastmod>` for a user: no column means "this
		// profile changed" (the comment count is derived), and a build time
		// would claim the page changed on every build.
		add(urlEntry{
			loc:        where.absolute("/u/" + url.PathEscape(username)),
			changeFreq: userChangeFrequency(now.Sub(p.lastSeen(record))),
			priority:   priorityString(priorityUser),
		})
	})
}

// commentCounts returns how many comment posts each account has written.
//
// One grouped query, through dbx's builder rather than a raw SQL string: the
// expression is the driver's business, and the only thing that has to be
// spelled right is the alias the scan reads back.
func (p *Plugin) commentCounts(app core.App) (map[string]int, error) {
	var rows []struct {
		User  string `db:"user"`
		Count int    `db:"count"`
	}

	err := app.RecordQuery(p.posts).
		Select("user", "COUNT(*) AS count").
		AndWhere(dbx.HashExp{"type": "comment"}).
		GroupBy("user").
		All(&rows)
	if err != nil {
		return nil, errors.Wrap(err, "sitemap: counting comments per account")
	}

	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.User] = row.Count
	}
	return counts, nil
}

// each walks a collection in id order, one page at a time.
func (p *Plugin) each(app core.App, collection, filter string, visit func(*core.Record)) error {
	return p.eachWithFilter(app, collection, filter, nil, visit)
}

// eachWithFilter is [each] with bind parameters.
//
// Paging is by offset over an `id` sort rather than a keyset cursor: the order
// is stable, so two builds emit the same URLs in the same order (a sitemap that
// reshuffles between builds churns a crawler's cache for no reason), and a row
// created mid-walk cannot push another row into a page already read.
func (*Plugin) eachWithFilter(app core.App, collection, filter string, params map[string]any, visit func(*core.Record)) error {
	if collection == "" {
		return nil
	}

	offset := 0
	for {
		records, err := app.FindRecordsByFilter(collection, filter, "id", pageSize, offset, params)
		if err != nil {
			return errors.Wrapf(err, "sitemap: listing %s", collection)
		}
		for _, record := range records {
			visit(record)
		}
		if len(records) < pageSize {
			return nil
		}
		offset += len(records)
	}
}

// lastPosted reads a record's last activity.
//
// The field names differ per collection and that is not a detail worth hiding:
// the forum's own collections stamp `created_at`/`updated_at` (their migrations
// define them), while PocketBase's auth collection — the shared `users` — uses
// the SYSTEM `created`/`updated` fields. Reading a name that does not exist
// yields the zero value, so this is a fallback chain rather than a branch on
// which collection the record came from.
func (*Plugin) lastPosted(record *core.Record) time.Time {
	for _, field := range []string{"last_posted_at", "created_at", "created"} {
		if stamp := record.GetDateTime(field); !stamp.IsZero() {
			return stamp.Time()
		}
	}
	return time.Time{}
}

// lastSeen reads an account's last activity.
//
// Upstream's `last_seen_at` has no counterpart on the shared `users`
// collection, so the account's own `updated` stamp stands in: a profile that
// changed (avatar, nickname, password) is a profile worth re-crawling sooner
// than one that has not moved.
func (*Plugin) lastSeen(record *core.Record) time.Time {
	for _, field := range []string{"updated", "updated_at", "created"} {
		if stamp := record.GetDateTime(field); !stamp.IsZero() {
			return stamp.Time()
		}
	}
	return time.Time{}
}
