// SPDX-FileCopyrightText: Copyright The Miniflux Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package template

import (
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/incurl/riff/pb/miniflux/locale"
	"github.com/incurl/riff/pb/miniflux/mediaproxy"
	"github.com/incurl/riff/pb/miniflux/model"
	"github.com/incurl/riff/pb/miniflux/reader/sanitizer"
	"github.com/incurl/riff/pb/miniflux/timezone"
	"github.com/incurl/riff/pb/miniflux/ui/static"
	"github.com/incurl/riff/pb/miniflux/urllib"
)

// Options are the instance facts a template can read.
//
// Upstream reads them from the package-level `config.Opts` global. The port
// carries them in one value, because they come from the instance's settings row
// and its mount path — not from a process-wide parse of the environment.
type Options struct {
	// BasePath is the mount prefix (`/flux`), used to build every URL in a page.
	BasePath string
	// RootURL is the instance's origin, used where an ABSOLUTE URL is needed (a
	// shared entry's canonical URL, an email link).
	RootURL string
	// APIEnabled publishes the REST API's existence to the settings page.
	APIEnabled bool
	// DisableLocalAuth hides the built-in login form. Unused by this port —
	// PocketBase owns credentials — but the template branches on it.
	DisableLocalAuth bool
	// WebAuthnEnabled and OIDCProviderName are false/empty here: this port has no
	// second factor and no OIDC of its own (PocketBase owns both). The template
	// branches on them, so the fields exist rather than being removed from it.
	WebAuthnEnabled  bool
	OIDCProviderName string

	// The media proxy's settings, which decide whether an image URL is rewritten
	// through the instance.
	MediaProxyMode          string
	MediaProxyResourceTypes []string
}

type funcMap struct {
	basePath  string
	opts      Options
	iconPaths map[string]string
	// mediaProxy is the settings the media-proxy template functions bind. It is
	// a value rather than a global for the same reason everything else here is:
	// the mode is an operator setting, not a process-wide constant.
	mediaProxy mediaproxy.Options
}

// Map returns a map of template functions that are compiled during template parsing.
func (f *funcMap) Map() template.FuncMap {
	// Pre-compute every icon URL once, as iconPath is called a lot during pages rendering.
	f.iconPaths = make(map[string]string, len(static.BinaryBundles))
	for filename, bundle := range static.BinaryBundles {
		f.iconPaths[filename] = f.basePath + "/icon/" + bundle.Checksum + "/" + filename
	}
	return template.FuncMap{
		"contains":         strings.Contains,
		"startsWith":       strings.HasPrefix,
		"formatFileSize":   formatFileSize,
		"dict":             dict,
		"truncate":         truncate,
		"isEmail":          isEmail,
		"baseURL":          func() string { return f.opts.BasePath },
		"apiEnabled":       func() bool { return f.opts.APIEnabled },
		"rootURL":          func() string { return f.opts.RootURL },
		"disableLocalAuth": func() bool { return f.opts.DisableLocalAuth },
		"webAuthnEnabled":  func() bool { return f.opts.WebAuthnEnabled },
		"oidcProviderName": func() string { return f.opts.OIDCProviderName },
		"hasOAuth2Provider": func(_ string) bool {
			return false // this port has no OAuth2 of its own; PocketBase owns it
		},
		"hasAuthProxy": func() bool {
			return false // this port has no auth proxy
		},
		// routePath builds an absolute link under the module's mount point.
		//
		// # The numeric verb is normalised, and that is load-bearing
		//
		// Upstream's record ids are int64, so its templates spell every id
		// `%d` — `/category/%d/entries`, `/feed/%d/edit`, `/entry/star/%d`. This
		// port's ids are PocketBase record ids: STRINGS. Handing a string to
		// `%d` does not fail loudly, it renders Go's error marker, so the link
		// becomes `/flux/category/%!d(string=abc123)/entries` and every category
		// and feed link on every page is broken while the page itself renders
		// perfectly. Normalising the verb to `%s` and stringifying the arguments
		// keeps upstream's templates untouched, which is the point of porting
		// them.
		"routePath": func(format string, args ...any) string {
			if len(args) == 0 {
				return f.basePath + format
			}

			normalised := strings.ReplaceAll(format, "%d", "%s")
			values := make([]any, len(args))
			for index, arg := range args {
				values[index] = fmt.Sprint(arg)
			}

			return f.basePath + fmt.Sprintf(normalised, values...)
		},
		"untrustedURL": untrustedURL,
		"safeCSS": func(str string) template.CSS {
			return template.CSS(str)
		},
		"safeJS": func(str string) template.JS {
			return template.JS(str)
		},
		"safeHTML": func(str string) template.HTML {
			return template.HTML(str)
		},
		"proxyFilter": f.mediaProxy.RewriteDocumentWithRelativeProxyURL,
		"proxyURL": func(link string) string {
			mediaProxyMode := f.opts.MediaProxyMode

			if mediaProxyMode == "all" || (mediaProxyMode != "none" && !urllib.IsHTTPS(link)) {
				return f.mediaProxy.ProxifyRelativeURL(link)
			}

			return link
		},
		"mustBeProxyfied": func(mediaType string) bool {
			return slices.Contains(f.opts.MediaProxyResourceTypes, mediaType)
		},
		"domain": urllib.Domain,
		"replace": func(str, old, new string) string {
			return strings.Replace(str, old, new, 1)
		},
		"isodate": func(ts time.Time) string {
			return ts.Format("2006-01-02 15:04:05")
		},
		"theme_color": model.ThemeColor,
		"iconPath":    f.iconPath,
		"icon":        f.iconFunc(),
		"deRef": func(i *int) int {
			// A nil counter is how the model says "not computed" — the category
			// list omits its counts unless asked. Dereferencing it panicked, which
			// took the whole page down for a value that is legitimately absent.
			if i == nil {
				return 0
			}
			return *i
		},
		"duration":  duration,
		"urlEncode": url.PathEscape,
		"subtract": func(a, b int) int {
			return a - b
		},
		"queryString": func(params map[string]any) string {
			if len(params) == 0 {
				return ""
			}

			values := url.Values{}
			for key, value := range params {
				switch v := value.(type) {
				case string:
					if v != "" {
						values.Set(key, v)
					}
				case int:
					if v != 0 {
						values.Set(key, strconv.Itoa(v))
					}
				case int64:
					if v != 0 {
						values.Set(key, strconv.FormatInt(v, 10))
					}
				case bool:
					if v {
						values.Set(key, "1")
					}
				default:
					if value != nil {
						str := fmt.Sprint(value)
						if str != "" {
							values.Set(key, str)
						}
					}
				}
			}

			encoded := values.Encode()
			if encoded == "" {
				return ""
			}

			return "?" + encoded
		},

		// These three are PLACEHOLDERS, replaced per request with the language's own
		// printer (engine.go's Render rebinds them on a clone). template.Funcs
		// requires every value to be a function, so they cannot simply be absent —
		// and a template executed WITHOUT the rebinding renders an empty string
		// rather than a raw key, which is the quieter failure.
		"elapsed": func(_ string, _ time.Time) string {
			return ""
		},
		"t": func(_ any, _ ...any) string {
			return ""
		},
		"plural": func(_ string, _ int, _ ...any) string {
			return ""
		},
	}
}

func (f *funcMap) iconPath(filename string) string {
	return f.iconPaths[filename]
}

func (f *funcMap) iconFunc() func(string) template.HTML {
	// Concatenation is used instead of fmt.Sprintf,
	// as it's much faster, and this function is called
	// a bunch of times per feed item on the main page.
	prefix := `<svg class="icon" aria-hidden="true"><use href="` + f.iconPath("sprite.svg") + `#icon-`
	const suffix = `"/></svg>`
	return func(iconName string) template.HTML {
		return template.HTML(prefix + iconName + suffix)
	}
}

func dict(values ...any) (map[string]any, error) {
	if len(values)%2 != 0 {
		return nil, errors.New("dict expects an even number of arguments")
	}
	dict := make(map[string]any, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		key, ok := values[i].(string)
		if !ok {
			return nil, errors.New("dict keys must be strings")
		}
		dict[key] = values[i+1]
	}
	return dict, nil
}

func truncate(str string, max int) string {
	if max <= 0 {
		panic("truncate: max must be greater than zero")
	}

	// Template callers pass feed titles from remote content. Scanning and
	// allocating the entire untrusted input just to truncate it could create a
	// denial-of-service risk, so stop as soon as we reach the requested limit.
	runeCount := 0
	for i := range str {
		if runeCount == max {
			return str[:i] + "…"
		}
		runeCount++
	}

	return str
}

func isEmail(str string) bool {
	_, err := mail.ParseAddress(str)
	return err == nil
}

// untrustedURL validates a feed-supplied URL against the sanitizer's scheme
// allowlist before exposing it to html/template. Returns "#" for unsafe URLs
// (e.g. javascript:, data:) so anchors render as inert links.
//
// Go's built-in html/template URL filter only allows http(s), mailto, and
// relative URLs — too narrow for feeds which legitimately use schemes like
// magnet:, feed:, webcal:, and tel:.
func untrustedURL(rawURL string) template.URL {
	if !sanitizer.HasValidURIScheme(rawURL) {
		return template.URL("#")
	}
	return template.URL(rawURL)
}

// Returns the duration in human readable format (hours and minutes).
func duration(t time.Time) string {
	return durationImpl(t, time.Now())
}

// durationImpl accepts a `now` argument so a test can pin the clock.
func durationImpl(t time.Time, now time.Time) string {
	if t.IsZero() {
		return ""
	}

	if diff := t.Sub(now); diff >= 0 {
		// Round to nearest second to get e.g. "14m56s" rather than "14m56.245483933s"
		return diff.Round(time.Second).String()
	}
	return ""
}

func elapsedTime(printer *locale.Printer, tz string, t time.Time) string {
	if t.IsZero() {
		return printer.Print("time_elapsed.not_yet")
	}

	now := timezone.Now(tz)
	t = timezone.Convert(tz, t)
	if now.Before(t) {
		return printer.Print("time_elapsed.not_yet")
	}

	diff := now.Sub(t)
	// Duration in seconds
	s := diff.Seconds()
	// Duration in days
	d := int(s / 86400)
	switch {
	case s < 60:
		return printer.Print("time_elapsed.now")
	case s < 3600:
		minutes := int(diff.Minutes())
		return printer.Plural("time_elapsed.minutes", minutes, minutes)
	case s < 86400:
		hours := int(diff.Hours())
		return printer.Plural("time_elapsed.hours", hours, hours)
	case d == 1:
		return printer.Print("time_elapsed.yesterday")
	case d < 21:
		return printer.Plural("time_elapsed.days", d, d)
	case d < 31:
		weeks := int(math.Round(float64(d) / 7))
		return printer.Plural("time_elapsed.weeks", weeks, weeks)
	case d < 365:
		months := int(math.Round(float64(d) / 30))
		return printer.Plural("time_elapsed.months", months, months)
	default:
		years := int(math.Round(float64(d) / 365))
		return printer.Plural("time_elapsed.years", years, years)
	}
}

func formatFileSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	base := math.Log(float64(b)) / math.Log(unit)
	number := math.Pow(unit, base-math.Floor(base))
	return fmt.Sprintf("%.1f %ciB", number, "KMGTPE"[int64(base)-1])
}
