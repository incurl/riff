package sitemap

import (
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// robotsRule is one line-or-pair a robots.txt entry contributes.
//
// Upstream's entry API is an array of arrays (`['user_agent' => '*', 'disallow'
// => '/admin']`), with `sitemap` as a global directive that does not belong to a
// user agent. The struct keeps that distinction: a rule with a non-empty
// sitemap is hoisted to the bottom of the file rather than emitted inside a
// group.
type robotsRule struct {
	// userAgent defaults to "*".
	userAgent string
	// disallow and allow are the two path directives.
	disallow string
	allow    string
	// crawlDelay is in seconds, emitted only when non-empty.
	crawlDelay string
	// sitemap is the global `Sitemap:` directive.
	sitemap string
}

// robotsEntries returns the entries, in upstream's registration order.
//
// The order is load-bearing only in that every `*` rule lands in ONE group (the
// generator groups by user agent), so the file has a single `User-agent: *`
// block followed by the sitemap line — which is what a crawler expects and what
// upstream emits.
func (*Plugin) robotsEntries(app core.App, where site) []robotsRule {
	set := readSettings(app)

	rules := []robotsRule{
		// The forum's admin panel. Its path is the module's (`/forum/admin`),
		// which is why it is derived from the mount path rather than
		// hard-coded to upstream's `/admin`.
		{userAgent: "*", disallow: where.basePath + "/admin"},
		{userAgent: "*", disallow: where.basePath + "/admin/"},
		// The forum's API.
		{userAgent: "*", disallow: where.basePath + "/api"},
		{userAgent: "*", disallow: where.basePath + "/api/"},
		// The host's PocketBase dashboard. It is a riff addition: upstream's
		// admin lives inside the forum, this port's lives at `/_/` on the
		// listener root, and a robots.txt served at the host root is the only
		// place that can say so.
		{userAgent: "*", disallow: "/_"},
		{userAgent: "*", disallow: "/_/"},
		// The account-only pages. Upstream derives these from its route names
		// and skips the ones that do not exist; this port has no password
		// reset and no email confirmation (see deviations §16a), so they are
		// simply absent here rather than pointing at nothing.
		{userAgent: "*", disallow: where.basePath + "/settings"},
		{userAgent: "*", disallow: where.basePath + "/notifications"},
		{userAgent: "*", disallow: where.basePath + "/login"},
		{userAgent: "*", disallow: where.basePath + "/logout"},
		// The sitemap itself, as the protocol's global directive.
		{sitemap: where.absolute("/sitemap.xml")},
	}

	// The exclusions mirror the sitemap: an entry the operator excluded from
	// the sitemap is also disallowed here, so a crawler does not keep asking
	// for pages the sitemap deliberately omits (upstream's `UserEntry` and
	// `TagEntry`, which are enabled by the same two settings).
	if set.excludeUsers {
		rules = append(rules, robotsRule{userAgent: "*", disallow: where.basePath + "/u/"})
	}
	if set.excludeTags {
		rules = append(rules,
			robotsRule{userAgent: "*", disallow: where.basePath + "/t/"},
			robotsRule{userAgent: "*", disallow: where.basePath + "/tags"},
		)
	}

	return rules
}

// renderRobots renders the robots.txt body.
//
// It is upstream's `RobotsGenerator::generate`: rules grouped by user agent in
// the order their agent was first seen, a blank line after each group, and the
// `Sitemap:` lines last (they are global, not part of a group).
//
// The content ends with a newline. Upstream's `implode("\n", …)` does not, but a
// text file that ends mid-line is the kind of detail a proxy or an editor will
// silently rewrite, and every robots.txt parser treats the trailing newline as
// whitespace.
func renderRobots(rules []robotsRule) string {
	var (
		order  []string
		groups = map[string][]robotsRule{}
		smaps  []string
	)

	for _, rule := range rules {
		if rule.sitemap != "" {
			smaps = append(smaps, rule.sitemap)
			continue
		}

		agent := rule.userAgent
		if agent == "" {
			agent = "*"
		}
		if _, seen := groups[agent]; !seen {
			order = append(order, agent)
		}
		groups[agent] = append(groups[agent], rule)
	}

	var b strings.Builder

	for _, agent := range order {
		b.WriteString("User-agent: ")
		b.WriteString(agent)
		b.WriteString("\n")

		for _, rule := range groups[agent] {
			if rule.disallow != "" {
				b.WriteString("Disallow: ")
				b.WriteString(rule.disallow)
				b.WriteString("\n")
			}
			if rule.allow != "" {
				b.WriteString("Allow: ")
				b.WriteString(rule.allow)
				b.WriteString("\n")
			}
			if rule.crawlDelay != "" {
				b.WriteString("Crawl-delay: ")
				b.WriteString(rule.crawlDelay)
				b.WriteString("\n")
			}
		}

		// The blank line between groups, as upstream writes it.
		b.WriteString("\n")
	}

	for _, sitemap := range smaps {
		b.WriteString("Sitemap: ")
		b.WriteString(sitemap)
		b.WriteString("\n")
	}

	return b.String()
}
