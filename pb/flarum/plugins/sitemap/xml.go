package sitemap

import (
	"bytes"
	"encoding/xml"
	"strconv"
	"time"
)

// The sitemap protocol's namespaces, as upstream writes them.
// The URIs are `http://` BY SPECIFICATION: they are XML namespace NAMES, not
// addresses to fetch, and the sitemap protocol defines them with that scheme.
// Rewriting them to https would make the document invalid.
const (
	namespaceSitemap = "http://www.sitemaps.org/schemas/sitemap/0.9" //nolint:revive // the protocol's namespace name
	namespaceXHTML   = "http://www.w3.org/1999/xhtml"                //nolint:revive // the protocol's namespace name
)

// setLimit is upstream's `UrlSet::AMOUNT_LIMIT`: the sitemap protocol's cap of
// 50000 URLs per file. A forum above it is split into several sets, which is
// what the index exists for.
const setLimit = 50000

// w3cLayout is Carbon's `toW3cString()` (`Y-m-d\TH:i:sP`) — the shape upstream
// writes into `<lastmod>`: an offset-based timestamp, not `RFC3339`'s `Z` form.
//
// Both are valid `<lastmod>` values, and the repo pins the exact bytes rather
// than arguing about which is nicer.
const w3cLayout = "2006-01-02T15:04:05-07:00"

// urlEntry is one `<url>` in a set.
type urlEntry struct {
	// loc is the absolute URL. The protocol requires it.
	loc string
	// lastMod is omitted when zero (upstream's `lastModifiedAt` may be null).
	lastMod time.Time
	// changeFreq is one of the protocol's values, e.g. "daily"; it is only
	// emitted when the operator asked for `<changefreq>`.
	changeFreq string
	// priority is "0.0"–"1.0"; it is only emitted when the operator asked
	// for `<priority>`.
	priority string
}

// renderURLSet renders one set, exactly as upstream's `UrlSet::toXml` does:
// no indentation (upstream disables it to keep memory down, and the bytes are
// the contract a crawler reads, not a human).
func renderURLSet(urls []urlEntry, set settings) []byte {
	var b bytes.Buffer

	b.WriteString(xml.Header)
	b.WriteString(`<urlset xmlns="` + namespaceSitemap + `" xmlns:xhtml="` + namespaceXHTML + `">`)

	for _, entry := range urls {
		b.WriteString("<url><loc>")
		escapeText(&b, entry.loc)
		b.WriteString("</loc>")

		if !entry.lastMod.IsZero() {
			b.WriteString("<lastmod>")
			b.WriteString(entry.lastMod.UTC().Format(w3cLayout))
			b.WriteString("</lastmod>")
		}

		if set.includeChangeFreq && entry.changeFreq != "" {
			b.WriteString("<changefreq>")
			escapeText(&b, entry.changeFreq)
			b.WriteString("</changefreq>")
		}

		if set.includePriority && entry.priority != "" {
			b.WriteString("<priority>")
			escapeText(&b, entry.priority)
			b.WriteString("</priority>")
		}

		b.WriteString("</url>")
	}

	b.WriteString("</urlset>")

	return b.Bytes()
}

// renderIndex renders the sitemap index, as upstream's `Sitemap::toXML` does.
//
// The index is always served, even for a single set: robots.txt and every
// search-engine console advertise ONE url (`/sitemap.xml`), and the set count
// may change between visits, so the index is the stable entry point.
func renderIndex(setCount int, baseURL string, lastModified time.Time) []byte {
	var b bytes.Buffer

	b.WriteString(xml.Header)
	b.WriteString(`<sitemapindex xmlns="` + namespaceSitemap + `">`)

	for i := 0; i < setCount; i++ {
		b.WriteString("<sitemap><loc>")
		escapeText(&b, baseURL+"/"+strconv.Itoa(i)+".xml")
		b.WriteString("</loc><lastmod>")
		b.WriteString(lastModified.UTC().Format(w3cLayout))
		b.WriteString("</lastmod></sitemap>")
	}

	b.WriteString("</sitemapindex>")

	return b.Bytes()
}

// escapeText writes XML-escaped element text.
func escapeText(b *bytes.Buffer, text string) {
	_ = xml.EscapeText(b, []byte(text))
}

// priorityString formats a priority the way upstream's `(string) $priority`
// does for the three values the resources use: `0.9`, `0.5`, `0.3`.
func priorityString(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// discussionChangeFrequency is upstream's
// `Discussion::dynamicFrequency`: a discussion touched today is worth crawling
// hourly, one from last month monthly.
//
// It only reaches the XML when the operator turned `<changefreq>` on; the
// static `frequency()` fallback (`daily`) is used otherwise, and the static
// value is what the setting's help text promises.
func discussionChangeFrequency(age time.Duration) string {
	switch {
	case age < 24*time.Hour:
		return "hourly"
	case age < 7*24*time.Hour:
		return "daily"
	case age < 30*24*time.Hour:
		return "weekly"
	default:
		return "monthly"
	}
}

// userChangeFrequency is upstream's `User::dynamicFrequency`: an account seen
// this week is worth a weekly crawl, a dormant one yearly.
func userChangeFrequency(age time.Duration) string {
	switch {
	case age < 7*24*time.Hour:
		return "weekly"
	case age < 30*24*time.Hour:
		return "monthly"
	default:
		return "yearly"
	}
}
