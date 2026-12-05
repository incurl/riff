package miniflux

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The FORM CONTRACT, which is where three of the five reported bugs lived.
//
// The templates are upstream's and the handlers are this port's, and nothing
// type-checks the join between them. Every mismatch has the same shape and the
// same symptom: the handler reads a field the form does not send, gets "", and
// answers with whatever its "required" guard says — which is why "create
// categories fail" and "subscribing fails" both arrived as a validation message
// rather than as an error anyone could act on.
//
// Two checks, both driven by the RENDERED pages rather than by the template files,
// so a form that only appears under a condition is still covered.

// formPattern captures a form and its body.
// formPattern captures a form: its action, its METHOD (which matters — see the
// routed check below), and its body.
var formPattern = regexp.MustCompile(`(?s)<form([^>]*)action="([^"]+)"([^>]*)>(.*?)</form>`)

// methodPattern captures a form method attribute.
var methodPattern = regexp.MustCompile(`method="([^"]+)"`)

// fieldNamePattern captures a named control inside a form.
var fieldNamePattern = regexp.MustCompile(`name="([^"]+)"`)

// mountedRoutePatterns reads the route table out of the source.
//
// # It parses the SOURCE, not a list
//
// A hand-written list of mounted routes is a second copy of mount.go, and the copy
// is the one that goes stale: the audit that found the missing pages was done by
// eye against grep output, and it missed /manifest.json because that route lives in
// static.go. Reading both files means a new route is covered the moment it is
// registered.
func mountedRoutePatterns(t *testing.T) []*regexp.Regexp {
	t.Helper()

	registration := regexp.MustCompile(`r\.(GET|POST|PUT|DELETE)\(prefix\+"([^"]+)"`)

	var patterns []*regexp.Regexp
	for _, name := range []string{"ui/mount.go", "ui/static.go"} {
		source, err := os.ReadFile(name)
		require.NoError(t, err, "read %s", name)

		for _, match := range registration.FindAllStringSubmatch(string(source), -1) {
			segments := strings.Split(match[2], "/")
			for index, segment := range segments {
				if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
					segments[index] = "[^/]+"
					continue
				}
				segments[index] = regexp.QuoteMeta(segment)
			}

			// The method is part of the pattern: a form that posts to a GET-only route
			// matches on the PATH and fails at the router, which is exactly how
			// `POST /settings` stayed broken while this test passed.
			patterns = append(patterns, regexp.MustCompile("^"+match[1]+" /flux"+strings.Join(segments, "/")+"$"))
		}
	}

	require.NotEmpty(t, patterns, "no routes were parsed; the registration spelling changed")
	return patterns
}

// collectedForm is one `<form>` found on a rendered page.
type collectedForm struct {
	action string
	method string
	fields []string
}

// formsOnPage renders a page and appends its forms.
func formsOnPage(t *testing.T, path string, forms []collectedForm) []collectedForm {
	t.Helper()

	app := newTestApp(t)
	store := NewStore(app)
	user := newTestUser(t, app, "reader")
	category := testCategory(t, store, user.Id)
	feed := newTestFeed(t, store, user.Id, "https://example.org/feed.xml")

	mux := mountTestModule(t, app)
	session := signIn(t, mux)

	// Placeholders are expanded here rather than by the caller, so the caller stays
	// a list of page names.
	resolved := strings.NewReplacer("{category}", category.ID, "{feed}", feed.ID).Replace(path)

	// The login page redirects a reader who is already signed in, so it is fetched
	// WITHOUT the session — which is also how a reader reaches it.
	var body string
	var recorder *httptest.ResponseRecorder
	if resolved == "/flux/login" {
		recorder = httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, resolved, nil))
		body = recorder.Body.String()
	} else {
		body, recorder = signedInGet(t, mux, session, resolved)
	}

	require.Equal(t, http.StatusOK, recorder.Code, "%s rendered %d", resolved, recorder.Code)

	for _, match := range formPattern.FindAllStringSubmatch(body, -1) {
		fields := make([]string, 0, 8)
		for _, field := range fieldNamePattern.FindAllStringSubmatch(match[4], -1) {
			fields = append(fields, field[1])
		}

		// A form with no method submits GET, which is the HTML default.
		method := http.MethodGet
		if declared := methodPattern.FindStringSubmatch(match[1] + " " + match[3]); len(declared) == 2 {
			method = strings.ToUpper(declared[1])
		}

		forms = append(forms, collectedForm{action: match[2], method: method, fields: fields})
	}

	return forms
}

// formPages are the pages that carry a form a reader submits.
var formPages = []string{
	"/flux/login",
	"/flux/subscribe",
	"/flux/category/create",
	"/flux/category/{category}/edit",
	"/flux/feed/{feed}/edit",
	"/flux/keys/create",
	"/flux/import",
	"/flux/settings",
}

// TestForms_EveryActionIsRouted pins that no form posts to a page that is not
// there.
//
// This is the /fetch and /entry/save class: an unmounted action does not 404, it
// answers the reader's root handler, so the form appears to submit and the reader
// lands somewhere unrelated.
func TestForms_EveryActionIsRouted(t *testing.T) {
	routes := mountedRoutePatterns(t)

	var forms []collectedForm
	for _, path := range formPages {
		forms = formsOnPage(t, path, forms)
	}

	require.NotEmpty(t, forms, "no forms were found; the parser or the pages changed")

	for _, form := range forms {
		routed := false
		for _, pattern := range routes {
			if pattern.MatchString(form.method + " " + form.action) {
				routed = true
				break
			}
		}

		assert.True(t, routed, "the form submits %s %s, which is not a mounted route", form.method, form.action)
	}
}

// TestForms_TheServerReadsOnlyFieldsTheFormSends is the half that catches a
// misspelled field.
//
// The table is what each handler READS. It is declared by hand because inferring it
// from the Go source cannot see a field read inside a helper the handler calls, and
// a rule that silently skips those is worse than one that makes a reader look.
//
// The assertion is a SUBSET: a form may send a field the handler ignores today, but
// a handler may not read a field the form never sends. That is the direction the
// bugs went — `category` was read and `category_id` was sent.
//
// # What this cannot catch
//
// Renaming the field in the HANDLER and leaving this table alone. I tried to close
// that with a third check — every declared field must appear as a read somewhere in
// the package — and then mutated the handler to prove it, and the check still
// PASSED, because `category_id` is read in two other handlers too. A test that stays
// green with the bug in place is worse than no test, so it was removed rather than
// kept for the appearance of coverage.
//
// Closing it properly needs the action -> handler mapping from mount.go plus the
// handler's own body (and one level of helper, since the subscribe form is read in
// `subscriptionRequestFromForm`). That is worth doing when someone next touches
// this area; until then, changing a handler's field name must update this table, and
// the table disagreeing with a form is what turns this red.
func TestForms_TheServerReadsOnlyFieldsTheFormSends(t *testing.T) {
	var forms []collectedForm
	for _, path := range formPages {
		forms = formsOnPage(t, path, forms)
	}

	// action pattern -> the fields its handler reads.
	declared := map[string][]string{
		"/flux/login":                 {"username", "password", "redirect_url"},
		"/flux/subscribe":             {"url", "category_id"},
		"/flux/category/save":         {"title"},
		"/flux/keys/save":             {"description"},
		"/flux/category/[^/]+/update": {"title"},
		"/flux/feed/[^/]+/update":     {"title", "site_url", "category_id"},
	}

	checked := 0
	for _, form := range forms {
		for pattern, required := range declared {
			if !regexp.MustCompile("^" + pattern + "$").MatchString(form.action) {
				continue
			}

			checked++
			sent := make(map[string]bool, len(form.fields))
			for _, field := range form.fields {
				sent[field] = true
			}

			for _, want := range required {
				assert.True(t, sent[want],
					"%s reads %q but the form does not send it (it sends %v)",
					form.action, want, form.fields)
			}
		}
	}

	assert.Positive(t, checked, "no form matched a declared contract; the table or the actions changed")
}
