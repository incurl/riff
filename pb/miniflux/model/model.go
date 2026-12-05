// Package model holds the Miniflux v2 domain types, ported from upstream's
// internal/model.
//
// It is a LEAF package on purpose: the feed parsers, the sanitizer, the filter
// and the store all need these types, and the module's handlers need all of
// those. Putting the types in the module's own package would make the parsers
// import the module that imports the parsers — an import cycle — so they live
// here where everything can reach them and nothing here reaches back.
//
// The types keep upstream's names and its business rules. Two things differ,
// both consequences of the store:
//
//   - Every id is a PocketBase record id (a string) rather than upstream's
//     int64. Nothing in the port exposes an integer id, so the REST API's
//     `{feedID}` and `{entryID}` path segments carry the record id verbatim.
//
//   - Upstream's package-level `config.Opts` is replaced by values passed in
//     (see [PollingOptions]), because the settings live in the database and a
//     worker that cached them at boot would keep polling on a stale interval
//     after an operator changed it.
package model

import (
	"io"
	"strings"
	"time"
)

// The domain types, ported from upstream's internal/model.
//
// Two things changed from upstream, and both are consequences of the store:
//
//   - Every id is a PocketBase record id (a string) rather than upstream's
//     int64. Nothing here exposes an integer id, so the REST API's `{feedID}`
//     and `{entryID}` path segments carry the record id verbatim.
//
//   - The non-persisted fields upstream keeps on the struct (unread counters,
//     the resolved category, the icon) are kept here too, because the UI
//     templates and the API render them — they are filled by the store's
//     listing queries, not by a join in the database.

// Entry statuses, as upstream spells them.
const (
	// EntryStatusUnread is an entry the reader has not opened.
	EntryStatusUnread = "unread"
	// EntryStatusRead is an entry the reader has opened or marked read.
	EntryStatusRead = "read"
)

// The polling schedulers, as upstream spells them.
const (
	// SchedulerRoundRobin polls every feed on the same interval, bounded by a
	// configured minimum and maximum.
	SchedulerRoundRobin = "round_robin"
	// SchedulerEntryFrequency polls a feed more often the more often it
	// publishes: the interval is a week divided by the feed's weekly entry
	// count, clamped to the configured bounds.
	SchedulerEntryFrequency = "entry_frequency"
)

// DefaultFeedSorting and DefaultFeedSortingDirection are upstream's defaults
// for the scheduler's feed ordering.
//
// Sorting by the parsing-error count descending is a business rule, not a
// preference: a broken feed that has failed many times is polled LAST, so a
// handful of dead feeds cannot crowd out the healthy ones on a shared worker
// pool.
const (
	DefaultFeedSorting          = "parsing_error_count"
	DefaultFeedSortingDirection = "desc"
)

// MaxEntryIDsLimit is the cap on the entry-ID-list endpoints, which answer
// with identifiers only and are therefore much cheaper per row.
const MaxEntryIDsLimit = 10000

// Category is a folder a feed is filed under.
//
// Upstream's `categories` table, minus the integer id.
type Category struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
	Title  string `json:"title"`
	// HideGlobally hides this category's feeds from the "all feeds" views.
	HideGlobally bool `json:"hide_globally"`

	// Counters, filled by the listing query when asked for. Pointers so an
	// absent counter stays absent: upstream's `/v1/categories?counts=true`
	// relies on the field being OMITTED rather than zero.
	FeedCount   *int `json:"feed_count,omitempty"`
	TotalUnread *int `json:"total_unread,omitempty"`
}

// Categories is a list of categories.
type Categories []Category

// Feed is one reader's subscription to one feed.
//
// Upstream keeps one feed row per USER rather than sharing a feed between
// users, and the port preserves that: the read and starred state is per
// reader, so a shared row would make two readers' states collide.
type Feed struct {
	ID          string `json:"id"`
	UserID      string `json:"user_id"`
	FeedURL     string `json:"feed_url"`
	SiteURL     string `json:"site_url"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Language    string `json:"language"`

	// The scheduler's two clocks. NextCheckAt is what the cron scan reads;
	// CheckedAt is what the UI and /flux/status report.
	CheckedAt   time.Time `json:"checked_at"`
	NextCheckAt time.Time `json:"next_check_at"`

	// Conditional-GET state, so an unchanged feed costs a 304 and no parse.
	EtagHeader         string `json:"etag_header"`
	LastModifiedHeader string `json:"last_modified_header"`

	// The broken-feed state. ParsingErrorCount drives both the UI's "this
	// feed is broken" affordance and the scheduler's ordering.
	ParsingErrorMsg   string `json:"parsing_error_message"`
	ParsingErrorCount int    `json:"parsing_error_count"`

	// The seven rule columns, kept as opaque text so upstream's own parsers
	// stay the only thing that understands them.
	ScraperRules          string `json:"scraper_rules"`
	RewriteRules          string `json:"rewrite_rules"`
	BlocklistRules        string `json:"blocklist_rules"`
	KeeplistRules         string `json:"keeplist_rules"`
	BlockFilterEntryRules string `json:"block_filter_entry_rules"`
	KeepFilterEntryRules  string `json:"keep_filter_entry_rules"`
	URLRewriteRules       string `json:"urlrewrite_rules"`

	// Per-feed HTTP identity and credentials.
	UserAgent string `json:"user_agent"`
	Cookie    string `json:"cookie"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	ProxyURL  string `json:"proxy_url"`

	// Behaviour flags.
	Disabled                    bool `json:"disabled"`
	NoMediaPlayer               bool `json:"no_media_player"`
	IgnoreHTTPCache             bool `json:"ignore_http_cache"`
	AllowSelfSignedCertificates bool `json:"allow_self_signed_certificates"`
	// FetchViaProxy is stored as the `use_proxy` column: PocketBase reserves
	// the substring `_via_` in a field name. See the migration.
	FetchViaProxy      bool `json:"fetch_via_proxy"`
	HideGlobally       bool `json:"hide_globally"`
	DisableHTTP2       bool `json:"disable_http2"`
	Crawler            bool `json:"crawler"`
	IgnoreEntryUpdates bool `json:"ignore_entry_updates"`

	// RefreshInterval is a per-feed polling interval in MINUTES, overriding
	// the instance scheduler. Zero means "use the instance scheduler". This
	// field does not exist upstream; it is the per-feed knob the port adds.
	RefreshInterval int `json:"refresh_interval"`

	// Non-persisted: resolved by the store's listing queries.
	Category *Category `json:"category,omitempty"`
	Icon     *Icon     `json:"icon"`
	Entries  Entries   `json:"entries,omitempty"`

	// Internal, never serialised. TTL and IconURL come from a parse; the
	// counters come from a listing query.
	TTL                    time.Duration `json:"-"`
	IconURL                string        `json:"-"`
	UnreadCount            int           `json:"-"`
	ReadCount              int           `json:"-"`
	NumberOfVisibleEntries int           `json:"-"`
}

// Feeds is a list of feeds.
type Feeds []*Feed

// FeedCounters is the per-feed read/unread tally the sidebar renders.
type FeedCounters struct {
	ReadCounters   map[string]int `json:"reads"`
	UnreadCounters map[string]int `json:"unreads"`
}

// WithCategoryID points the feed at a category.
func (f *Feed) WithCategoryID(categoryID string) {
	f.Category = &Category{ID: categoryID}
}

// WithTranslatedErrorMessage records a fetch or parse failure and counts it.
func (f *Feed) WithTranslatedErrorMessage(message string) {
	f.ParsingErrorCount++
	f.ParsingErrorMsg = message
}

// ResetErrorCounter clears the failure state after a successful refresh.
func (f *Feed) ResetErrorCounter() {
	f.ParsingErrorCount = 0
	f.ParsingErrorMsg = ""
}

// CheckedNow stamps the feed as just-polled, defaulting the site URL.
//
// Upstream's SiteURL default is the feed URL, which is what a feed that
// declares no site link should link to.
func (f *Feed) CheckedNow() {
	f.CheckedAt = time.Now()

	if f.SiteURL == "" {
		f.SiteURL = f.FeedURL
	}
}

// ScheduleNextCheck sets NextCheckAt and returns the interval it chose.
//
// This is upstream's scheduling rule, preserved exactly, and it is the heart
// of the polling behaviour:
//
//  1. Start from the instance's round-robin minimum interval (or, under the
//     entry-frequency scheduler, a week divided by the feed's weekly entry
//     count times the configured factor, clamped to that scheduler's bounds).
//  2. Never poll sooner than the feed's OWN stated wish: the RSS TTL, the
//     Cache-Control max-age, the Expires header or a Retry-After all raise
//     the interval, and a feed that asks to be polled hourly is not polled
//     every minute because the operator set a low default.
//  3. Clamp to the scheduler's maximum, so a misconfigured feed that claims a
//     week-long TTL cannot disappear from the poller for a week.
//
// refreshDelay is the maximum of those HTTP/feed hints, already computed by
// the caller; zero means the feed said nothing.
//
// A per-feed RefreshInterval short-circuits steps 1 and 3: an operator who
// set an explicit interval for one feed gets it, still raised by the feed's
// own hints because those are the publisher's request.
func (f *Feed) ScheduleNextCheck(weeklyCount int, refreshDelay time.Duration, opts PollingOptions) time.Duration {
	interval := opts.RoundRobinMinInterval

	if opts.Scheduler == SchedulerEntryFrequency {
		if weeklyCount <= 0 {
			interval = opts.EntryFrequencyMaxInterval
		} else {
			interval = (7 * 24 * time.Hour) / time.Duration(weeklyCount*opts.EntryFrequencyFactor)
			interval = min(interval, opts.EntryFrequencyMaxInterval)
			interval = max(interval, opts.EntryFrequencyMinInterval)
		}
	}

	if f.RefreshInterval > 0 {
		// An explicit per-feed interval replaces the scheduler's choice, but
		// is still floored by the feed's own hints below.
		interval = time.Duration(f.RefreshInterval) * time.Minute
	}

	// Use the RSS TTL field, Retry-After, Cache-Control or Expires HTTP
	// headers if defined.
	interval = max(interval, refreshDelay)

	// Limit the max interval value for misconfigured feeds. A per-feed
	// override is the operator's own bound, so it is not clamped again.
	if f.RefreshInterval <= 0 {
		switch opts.Scheduler {
		case SchedulerEntryFrequency:
			interval = min(interval, opts.EntryFrequencyMaxInterval)
		default:
			// Round robin is the default scheduler, and an unrecognised value
			// falls back to it rather than leaving the interval unbounded.
			interval = min(interval, opts.RoundRobinMaxInterval)
		}
	}

	f.NextCheckAt = time.Now().Add(interval)
	return interval
}

// Entry is one item of a feed.
type Entry struct {
	ID          string     `json:"id"`
	UserID      string     `json:"user_id"`
	FeedID      string     `json:"feed_id"`
	Status      string     `json:"status"`
	Hash        string     `json:"hash"`
	Title       string     `json:"title"`
	URL         string     `json:"url"`
	CommentsURL string     `json:"comments_url"`
	Language    string     `json:"language"`
	Date        time.Time  `json:"published_at"`
	CreatedAt   time.Time  `json:"created_at"`
	ChangedAt   time.Time  `json:"changed_at"`
	Content     string     `json:"content"`
	Author      string     `json:"author"`
	ShareCode   string     `json:"share_code"`
	Starred     bool       `json:"starred"`
	ReadingTime int        `json:"reading_time"`
	Enclosures  Enclosures `json:"enclosures"`
	Feed        *Feed      `json:"feed,omitempty"`
	Tags        []string   `json:"tags"`
}

// NewEntry returns an entry with its slices and nested feed initialised, so a
// caller never has to nil-check them.
func NewEntry() *Entry {
	return &Entry{
		Enclosures: make(Enclosures, 0),
		Tags:       make([]string, 0),
		Feed: &Feed{
			Category: &Category{},
			Icon:     &Icon{},
		},
	}
}

// ShouldMarkAsReadOnView reports whether opening this entry should mark it
// read, honouring the reader's two preferences.
//
// The media-player rule is upstream's: a reader who wants an entry marked
// read only when its audio or video finishes playing must NOT have it marked
// read merely by opening the page.
func (e *Entry) ShouldMarkAsReadOnView(user *User) bool {
	// Already read: nothing to do. A removed entry is not marked as read.
	if e.Status != EntryStatusUnread {
		return false
	}

	// There is an enclosure and the reader wants the player to decide, so the
	// mark-as-read happens at playback completion instead.
	if user.MarkReadOnMediaPlayerCompletion && e.Enclosures.ContainsAudioOrVideo() {
		return false
	}

	return user.MarkReadOnView
}

// Entries is a list of entries.
type Entries []*Entry

// Enclosure is a media attachment of an entry.
//
// Upstream stores these in their own table. The port stores them as a JSON
// column on the entry: an enclosure is always read with its entry and never
// queried alone, so this removes a join from the entry list at the cost of one
// field. MediaProgression still works — the array is rewritten in place.
type Enclosure struct {
	// ID is synthesised from the entry id and the URL's position, because a
	// JSON column has no row id of its own. It is only used to address an
	// enclosure in a URL (the progression-save route), never to query.
	ID               string `json:"id"`
	UserID           string `json:"user_id"`
	EntryID          string `json:"entry_id"`
	URL              string `json:"url"`
	MimeType         string `json:"mime_type"`
	Size             int64  `json:"size"`
	MediaProgression int64  `json:"media_progression"`
}

// HTML5MimeType adjusts the MIME type so a browser's own player can play it.
//
// `video/m4v` is the one type browsers refuse to play inline under its real
// name.
func (e *Enclosure) HTML5MimeType() string {
	if e.MimeType == "video/m4v" {
		return "video/x-m4v"
	}
	return e.MimeType
}

// IsAudio reports whether the enclosure is audio.
func (e *Enclosure) IsAudio() bool {
	return strings.HasPrefix(strings.ToLower(e.MimeType), "audio/")
}

// IsVideo reports whether the enclosure is video.
func (e *Enclosure) IsVideo() bool {
	return strings.HasPrefix(strings.ToLower(e.MimeType), "video/")
}

// IsImage reports whether the enclosure is an image.
//
// The URL suffix fallback is upstream's: plenty of feeds declare no MIME type
// at all, and an extension is better than treating a picture as a download.
func (e *Enclosure) IsImage() bool {
	mimeType := strings.ToLower(e.MimeType)
	if strings.HasPrefix(mimeType, "image/") {
		return true
	}
	mediaURL := strings.ToLower(e.URL)
	return strings.HasSuffix(mediaURL, ".jpg") ||
		strings.HasSuffix(mediaURL, ".jpeg") ||
		strings.HasSuffix(mediaURL, ".png") ||
		strings.HasSuffix(mediaURL, ".gif")
}

// Enclosures is a list of enclosures.
type Enclosures []*Enclosure

// FindMediaPlayerEnclosure returns the first enclosure a media player can
// play, or nil.
func (el Enclosures) FindMediaPlayerEnclosure() *Enclosure {
	for _, enclosure := range el {
		if enclosure.URL != "" {
			if enclosure.IsAudio() || enclosure.IsVideo() {
				return enclosure
			}
		}
	}
	return nil
}

// MediaPlayerSources returns the playable enclosure followed by the others of
// the SAME kind, so a player can offer fallback sources.
//
// A video enclosure must not be offered an audio source as a fallback: the
// browser would play the audio and show no picture.
func (el Enclosures) MediaPlayerSources() Enclosures {
	mediaPlayerEnclosure := el.FindMediaPlayerEnclosure()
	if mediaPlayerEnclosure == nil {
		return nil
	}

	sources := Enclosures{mediaPlayerEnclosure}
	for _, enclosure := range el {
		if enclosure == mediaPlayerEnclosure || enclosure.URL == "" {
			continue
		}
		if enclosure.IsAudio() == mediaPlayerEnclosure.IsAudio() &&
			enclosure.IsVideo() == mediaPlayerEnclosure.IsVideo() {
			sources = append(sources, enclosure)
		}
	}

	return sources
}

// ContainsAudioOrVideo reports whether any enclosure is playable, which is
// what the mark-as-read-on-playback preference asks about.
func (el Enclosures) ContainsAudioOrVideo() bool {
	for _, enclosure := range el {
		if enclosure.IsAudio() || enclosure.IsVideo() {
			return true
		}
	}
	return false
}

// Icon is a feed's favicon.
//
// Upstream has an `icons` table plus a `feed_icons` junction. The port keeps
// the junction's meaning by pointing a feed at one icon row, so two feeds with
// the same favicon still share it — upstream dedupes on the content hash, and
// the unique index on `hash` here does the same.
type Icon struct {
	ID         string `json:"id"`
	Hash       string `json:"hash"`
	MimeType   string `json:"mime_type"`
	Content    []byte `json:"-"`
	ExternalID string `json:"external_id"`

	// IconID is a PRESENCE FLAG, not an id: 1 when the feed has an icon, 0 when
	// it does not.
	//
	// Upstream's ids are int64 and its feed list compares `gt .Icon.IconID 0` to
	// decide whether to draw the favicon. This port's ids are strings, so a
	// string there would be an invalid comparison and would take the whole page
	// down; the flag keeps the template's test meaningful.
	IconID int `json:"icon_id"`
	// ExternalIconID is the id the `/feed-icon/{id}` route serves, which is this
	// port's record id.
	ExternalIconID string `json:"external_icon_id"`
}

// User is a reader's preferences.
//
// This is upstream's `users` table MINUS everything PocketBase already owns:
// username, password, is_admin, google_id, openid_connect_id and last_login_at
// are all gone, because PocketBase's auth collections and `memos_pat_*`
// tokens replace them. What is left is the reading experience, which
// PocketBase knows nothing about.
type User struct {
	ID string `json:"id"`

	// Username is the account's login name, resolved from the PocketBase record
	// per request and NEVER stored in the preferences row — PocketBase owns it,
	// and a copy here would be a second name that can disagree with the account's.
	//
	// It is on the struct because the layout renders it (the sidebar's
	// "logged in as"), and a template reading a field the model does not carry is
	// a page that fails to render rather than a page with a missing name.
	Username string `json:"username"`

	// Presentation.
	Theme             string `json:"theme"`
	Language          string `json:"language"`
	Timezone          string `json:"timezone"`
	Stylesheet        string `json:"stylesheet"`
	CustomJS          string `json:"custom_js"`
	ExternalFontHosts string `json:"external_font_hosts"`

	// Listing behaviour.
	EntryDirection         string  `json:"entry_sorting_direction"`
	EntryOrder             string  `json:"entry_sorting_order"`
	EntriesPerPage         int     `json:"entries_per_page"`
	GestureNav             string  `json:"gesture_nav"`
	DisplayMode            string  `json:"display_mode"`
	DefaultHomePage        string  `json:"default_home_page"`
	CategoriesSortingOrder string  `json:"categories_sorting_order"`
	MediaPlaybackRate      float64 `json:"media_playback_rate"`

	// Reading speed, used to estimate an entry's reading time.
	DefaultReadingSpeed int `json:"default_reading_speed"`
	CJKReadingSpeed     int `json:"cjk_reading_speed"`

	// The reader's OWN filter rules, applied on top of every feed's.
	BlockFilterEntryRules string `json:"block_filter_entry_rules"`
	KeepFilterEntryRules  string `json:"keep_filter_entry_rules"`

	// Behaviour toggles.
	MarkReadOnView                  bool `json:"mark_read_on_view"`
	MarkReadOnMediaPlayerCompletion bool `json:"mark_read_on_media_player_completion"`
	AlwaysOpenExternalLinks         bool `json:"always_open_external_links"`
	OpenExternalLinksInNewTab       bool `json:"open_external_links_in_new_tab"`
	KeyboardShortcuts               bool `json:"keyboard_shortcuts"`
	ShowReadingTime                 bool `json:"show_reading_time"`
	EntrySwipe                      bool `json:"entry_swipe"`

	// IsAdmin is NOT stored: it is the PocketBase superuser flag, resolved per
	// request. Keeping it on the struct lets the ported handlers and templates
	// read it the way upstream does without a second lookup everywhere.
	IsAdmin bool `json:"is_admin"`
}

// Users is a list of users.
type Users []*User

// PollingOptions is the instance's scheduling configuration, passed into
// ScheduleNextCheck rather than read from a package-level global.
//
// Upstream reads `config.Opts` from a package global. The port passes the
// values in, because the settings live in the database and a worker that
// cached them at boot would keep polling on a stale interval after an
// operator changed it.
type PollingOptions struct {
	// Scheduler is SchedulerRoundRobin or SchedulerEntryFrequency.
	Scheduler string

	// Round-robin bounds.
	RoundRobinMinInterval time.Duration
	RoundRobinMaxInterval time.Duration

	// Entry-frequency bounds and the divisor's factor.
	EntryFrequencyMinInterval time.Duration
	EntryFrequencyMaxInterval time.Duration
	EntryFrequencyFactor      int
}

// FeedCreationRequest is the body of a feed-subscribe request.
type FeedCreationRequest struct {
	FeedURL                     string `json:"feed_url"`
	CategoryID                  string `json:"category_id"`
	UserAgent                   string `json:"user_agent"`
	Cookie                      string `json:"cookie"`
	Username                    string `json:"username"`
	Password                    string `json:"password"`
	Crawler                     bool   `json:"crawler"`
	IgnoreEntryUpdates          bool   `json:"ignore_entry_updates"`
	Disabled                    bool   `json:"disabled"`
	NoMediaPlayer               bool   `json:"no_media_player"`
	IgnoreHTTPCache             bool   `json:"ignore_http_cache"`
	AllowSelfSignedCertificates bool   `json:"allow_self_signed_certificates"`
	FetchViaProxy               bool   `json:"fetch_via_proxy"`
	HideGlobally                bool   `json:"hide_globally"`
	DisableHTTP2                bool   `json:"disable_http2"`
	ScraperRules                string `json:"scraper_rules"`
	RewriteRules                string `json:"rewrite_rules"`
	BlocklistRules              string `json:"blocklist_rules"`
	KeeplistRules               string `json:"keeplist_rules"`
	BlockFilterEntryRules       string `json:"block_filter_entry_rules"`
	KeepFilterEntryRules        string `json:"keep_filter_entry_rules"`
	URLRewriteRules             string `json:"urlrewrite_rules"`
	ProxyURL                    string `json:"proxy_url"`
	// RefreshInterval is the per-feed polling override in minutes. Zero means
	// "use the instance scheduler".
	RefreshInterval int `json:"refresh_interval"`
}

// FeedModificationRequest is the body of a feed-update request. Every field is
// a pointer so an absent field leaves the stored value alone.
type FeedModificationRequest struct {
	FeedURL                     *string `json:"feed_url"`
	SiteURL                     *string `json:"site_url"`
	Title                       *string `json:"title"`
	Description                 *string `json:"description"`
	ScraperRules                *string `json:"scraper_rules"`
	RewriteRules                *string `json:"rewrite_rules"`
	BlocklistRules              *string `json:"blocklist_rules"`
	URLRewriteRules             *string `json:"urlrewrite_rules"`
	KeeplistRules               *string `json:"keeplist_rules"`
	BlockFilterEntryRules       *string `json:"block_filter_entry_rules"`
	KeepFilterEntryRules        *string `json:"keep_filter_entry_rules"`
	Crawler                     *bool   `json:"crawler"`
	IgnoreEntryUpdates          *bool   `json:"ignore_entry_updates"`
	UserAgent                   *string `json:"user_agent"`
	Cookie                      *string `json:"cookie"`
	Username                    *string `json:"username"`
	Password                    *string `json:"password"`
	CategoryID                  *string `json:"category_id"`
	Disabled                    *bool   `json:"disabled"`
	NoMediaPlayer               *bool   `json:"no_media_player"`
	IgnoreHTTPCache             *bool   `json:"ignore_http_cache"`
	AllowSelfSignedCertificates *bool   `json:"allow_self_signed_certificates"`
	FetchViaProxy               *bool   `json:"fetch_via_proxy"`
	HideGlobally                *bool   `json:"hide_globally"`
	DisableHTTP2                *bool   `json:"disable_http2"`
	ProxyURL                    *string `json:"proxy_url"`
	RefreshInterval             *int    `json:"refresh_interval"`
}

// Patch applies the request's present fields to a feed.
//
// The asymmetry between string and boolean fields is upstream's and is
// deliberate: an EMPTY string is treated as "not supplied" (a form that
// submits every field would otherwise blank a feed's title), while a false
// boolean is a real value (unchecking a box must clear the flag).
func (f *FeedModificationRequest) Patch(feed *Feed) {
	if f.FeedURL != nil && *f.FeedURL != "" {
		feed.FeedURL = *f.FeedURL
	}
	if f.SiteURL != nil && *f.SiteURL != "" {
		feed.SiteURL = *f.SiteURL
	}
	if f.Title != nil && *f.Title != "" {
		feed.Title = *f.Title
	}
	if f.Description != nil && *f.Description != "" {
		feed.Description = *f.Description
	}
	if f.ScraperRules != nil {
		feed.ScraperRules = *f.ScraperRules
	}
	if f.RewriteRules != nil {
		feed.RewriteRules = *f.RewriteRules
	}
	if f.URLRewriteRules != nil {
		feed.URLRewriteRules = *f.URLRewriteRules
	}
	if f.KeeplistRules != nil {
		feed.KeeplistRules = *f.KeeplistRules
	}
	if f.BlocklistRules != nil {
		feed.BlocklistRules = *f.BlocklistRules
	}
	if f.BlockFilterEntryRules != nil {
		feed.BlockFilterEntryRules = *f.BlockFilterEntryRules
	}
	if f.KeepFilterEntryRules != nil {
		feed.KeepFilterEntryRules = *f.KeepFilterEntryRules
	}
	if f.Crawler != nil {
		feed.Crawler = *f.Crawler
	}
	if f.IgnoreEntryUpdates != nil {
		feed.IgnoreEntryUpdates = *f.IgnoreEntryUpdates
	}
	if f.UserAgent != nil {
		feed.UserAgent = *f.UserAgent
	}
	if f.Cookie != nil {
		feed.Cookie = *f.Cookie
	}
	if f.Username != nil {
		feed.Username = *f.Username
	}
	if f.Password != nil {
		feed.Password = *f.Password
	}
	if f.CategoryID != nil && *f.CategoryID != "" {
		feed.WithCategoryID(*f.CategoryID)
	}
	if f.Disabled != nil {
		feed.Disabled = *f.Disabled
	}
	if f.NoMediaPlayer != nil {
		feed.NoMediaPlayer = *f.NoMediaPlayer
	}
	if f.IgnoreHTTPCache != nil {
		feed.IgnoreHTTPCache = *f.IgnoreHTTPCache
	}
	if f.AllowSelfSignedCertificates != nil {
		feed.AllowSelfSignedCertificates = *f.AllowSelfSignedCertificates
	}
	if f.FetchViaProxy != nil {
		feed.FetchViaProxy = *f.FetchViaProxy
	}
	if f.HideGlobally != nil {
		feed.HideGlobally = *f.HideGlobally
	}
	if f.DisableHTTP2 != nil {
		feed.DisableHTTP2 = *f.DisableHTTP2
	}
	if f.ProxyURL != nil {
		feed.ProxyURL = *f.ProxyURL
	}
	if f.RefreshInterval != nil {
		feed.RefreshInterval = *f.RefreshInterval
	}
}

// CategoryCreationRequest is the body of a category-create request.
type CategoryCreationRequest struct {
	Title        string `json:"title"`
	HideGlobally bool   `json:"hide_globally"`
}

// CategoryModificationRequest is the body of a category-update request.
type CategoryModificationRequest struct {
	Title        *string `json:"title"`
	HideGlobally *bool   `json:"hide_globally"`
}

// Patch applies the request's present fields to a category.
func (c *CategoryModificationRequest) Patch(category *Category) {
	if c.Title != nil {
		category.Title = *c.Title
	}
	if c.HideGlobally != nil {
		category.HideGlobally = *c.HideGlobally
	}
}

// UserModificationRequest is the body of a preferences-update request.
type UserModificationRequest struct {
	Theme                           *string  `json:"theme"`
	Language                        *string  `json:"language"`
	Timezone                        *string  `json:"timezone"`
	EntryDirection                  *string  `json:"entry_sorting_direction"`
	EntryOrder                      *string  `json:"entry_sorting_order"`
	Stylesheet                      *string  `json:"stylesheet"`
	CustomJS                        *string  `json:"custom_js"`
	ExternalFontHosts               *string  `json:"external_font_hosts"`
	EntriesPerPage                  *int     `json:"entries_per_page"`
	KeyboardShortcuts               *bool    `json:"keyboard_shortcuts"`
	ShowReadingTime                 *bool    `json:"show_reading_time"`
	EntrySwipe                      *bool    `json:"entry_swipe"`
	GestureNav                      *string  `json:"gesture_nav"`
	DisplayMode                     *string  `json:"display_mode"`
	DefaultReadingSpeed             *int     `json:"default_reading_speed"`
	CJKReadingSpeed                 *int     `json:"cjk_reading_speed"`
	DefaultHomePage                 *string  `json:"default_home_page"`
	CategoriesSortingOrder          *string  `json:"categories_sorting_order"`
	MarkReadOnView                  *bool    `json:"mark_read_on_view"`
	MarkReadOnMediaPlayerCompletion *bool    `json:"mark_read_on_media_player_completion"`
	MediaPlaybackRate               *float64 `json:"media_playback_rate"`
	BlockFilterEntryRules           *string  `json:"block_filter_entry_rules"`
	KeepFilterEntryRules            *string  `json:"keep_filter_entry_rules"`
	AlwaysOpenExternalLinks         *bool    `json:"always_open_external_links"`
	OpenExternalLinksInNewTab       *bool    `json:"open_external_links_in_new_tab"`
}

// Patch applies the request's present fields to a user.
//
// Unlike the feed patch, an empty string IS applied here: clearing the custom
// JS or the external font hosts is a real operation a reader performs, and
// silently ignoring it would leave a setting the form cannot clear.
func (u *UserModificationRequest) Patch(user *User) {
	if u.Theme != nil {
		user.Theme = *u.Theme
	}
	if u.Language != nil {
		user.Language = *u.Language
	}
	if u.Timezone != nil {
		user.Timezone = *u.Timezone
	}
	if u.EntryDirection != nil {
		user.EntryDirection = *u.EntryDirection
	}
	if u.EntryOrder != nil {
		user.EntryOrder = *u.EntryOrder
	}
	if u.Stylesheet != nil {
		user.Stylesheet = *u.Stylesheet
	}
	if u.CustomJS != nil {
		user.CustomJS = *u.CustomJS
	}
	if u.ExternalFontHosts != nil {
		user.ExternalFontHosts = *u.ExternalFontHosts
	}
	if u.EntriesPerPage != nil {
		user.EntriesPerPage = *u.EntriesPerPage
	}
	if u.KeyboardShortcuts != nil {
		user.KeyboardShortcuts = *u.KeyboardShortcuts
	}
	if u.ShowReadingTime != nil {
		user.ShowReadingTime = *u.ShowReadingTime
	}
	if u.EntrySwipe != nil {
		user.EntrySwipe = *u.EntrySwipe
	}
	if u.GestureNav != nil {
		user.GestureNav = *u.GestureNav
	}
	if u.DisplayMode != nil {
		user.DisplayMode = *u.DisplayMode
	}
	if u.DefaultReadingSpeed != nil {
		user.DefaultReadingSpeed = *u.DefaultReadingSpeed
	}
	if u.CJKReadingSpeed != nil {
		user.CJKReadingSpeed = *u.CJKReadingSpeed
	}
	if u.DefaultHomePage != nil {
		user.DefaultHomePage = *u.DefaultHomePage
	}
	if u.CategoriesSortingOrder != nil {
		user.CategoriesSortingOrder = *u.CategoriesSortingOrder
	}
	if u.MarkReadOnView != nil {
		user.MarkReadOnView = *u.MarkReadOnView
	}
	if u.MarkReadOnMediaPlayerCompletion != nil {
		user.MarkReadOnMediaPlayerCompletion = *u.MarkReadOnMediaPlayerCompletion
	}
	if u.MediaPlaybackRate != nil {
		user.MediaPlaybackRate = *u.MediaPlaybackRate
	}
	if u.BlockFilterEntryRules != nil {
		user.BlockFilterEntryRules = *u.BlockFilterEntryRules
	}
	if u.KeepFilterEntryRules != nil {
		user.KeepFilterEntryRules = *u.KeepFilterEntryRules
	}
	if u.AlwaysOpenExternalLinks != nil {
		user.AlwaysOpenExternalLinks = *u.AlwaysOpenExternalLinks
	}
	if u.OpenExternalLinksInNewTab != nil {
		user.OpenExternalLinksInNewTab = *u.OpenExternalLinksInNewTab
	}
}

// EntriesStatusUpdateRequest is the body of a bulk status change.
type EntriesStatusUpdateRequest struct {
	EntryIDs []string `json:"entry_ids"`
	Status   string   `json:"status"`
	Starred  *bool    `json:"starred"`
}

// EntryUpdateRequest is the body of an entry edit. Only the title and the
// content are editable; everything else belongs to the feed.
type EntryUpdateRequest struct {
	Title   *string `json:"title"`
	Content *string `json:"content"`
}

// Patch applies the request's present fields to an entry.
func (e *EntryUpdateRequest) Patch(entry *Entry) {
	if e.Title != nil && *e.Title != "" {
		entry.Title = *e.Title
	}
	if e.Content != nil && *e.Content != "" {
		entry.Content = *e.Content
	}
}

// EnclosureUpdateRequest is the body of a playback-progression save.
type EnclosureUpdateRequest struct {
	MediaProgression int64 `json:"media_progression"`
}

// SubscriptionDiscoveryRequest is the body of a feed-discovery request: the
// reader pastes a site URL and the server looks for feeds on it.
type SubscriptionDiscoveryRequest struct {
	URL                         string `json:"url"`
	UserAgent                   string `json:"user_agent"`
	Cookie                      string `json:"cookie"`
	Username                    string `json:"username"`
	Password                    string `json:"password"`
	ProxyURL                    string `json:"proxy_url"`
	FetchViaProxy               bool   `json:"fetch_via_proxy"`
	AllowSelfSignedCertificates bool   `json:"allow_self_signed_certificates"`
	DisableHTTP2                bool   `json:"disable_http2"`
}

// Subscription is one feed found on a page during discovery.
type Subscription struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	SiteURL string `json:"site_url"`
	Type    string `json:"type"`
}

// Subscriptions is a list of discovered subscriptions.
type Subscriptions []*Subscription

// FeedCreationRequestFromSubscriptionDiscovery carries the already-downloaded
// feed document alongside the creation request.
//
// It exists so a discovery that fetched the document ONCE can hand the bytes to
// feed creation instead of fetching it again — which matters twice over: it
// halves the requests to the publisher, and it guarantees the feed is created
// from the same bytes that were parsed for discovery, so the ETag and
// Last-Modified recorded on the row describe the document that was actually
// read.
type FeedCreationRequestFromSubscriptionDiscovery struct {
	// Content is the fetched document, re-readable.
	Content io.ReadSeeker
	// ETag and LastModified are the response's conditional-GET headers, stored
	// on the feed so the next poll can send them back.
	ETag         string
	LastModified string

	FeedCreationRequest
}

// Themes returns the list of available themes, as upstream's does.
//
// The map is keyed by the STORED value (what a reader's preference holds) and
// the value is the label the settings page shows.
func Themes() map[string]string {
	return map[string]string{
		"light_serif":       "Light - Serif",
		"light_sans_serif":  "Light - Sans Serif",
		"dark_serif":        "Dark - Serif",
		"dark_sans_serif":   "Dark - Sans Serif",
		"system_serif":      "System - Serif",
		"system_sans_serif": "System - Sans Serif",
	}
}

// ThemeColor returns the address-bar / browser colour for a theme.
//
// A `system` theme asks the browser for the colour the reader's OS is using, so
// it depends on the colour scheme the client reported; a dark theme is dark
// whatever the OS says.
//
// https://developer.mozilla.org/en-US/docs/Web/Manifest#theme_color
func ThemeColor(theme, colorScheme string) string {
	switch theme {
	case "dark_serif", "dark_sans_serif":
		return "#222"
	case "system_serif", "system_sans_serif":
		if colorScheme == "dark" {
			return "#222"
		}

		return "#fff"
	default:
		return "#fff"
	}
}
