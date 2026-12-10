//go:build integration

package app_test

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/web"
)

// The FORA brand as the layout draws it on every page: the brand kit's files,
// served from /static/brand/, the logo's text alternative, and the three icons
// the head links.
const (
	lockupImg = `<img class="brand-lockup" src="/static/brand/fora-lockup-small-on-dark.svg" ` +
		`alt="FORA protocol" width="163" height="28">`
	sealImg = `<img class="brand-seal" src="/static/brand/fora-mark-small.svg" ` +
		`alt="FORA protocol" width="32" height="32">`
	// The top bar's logo link holds the lockup and nothing else; the console's
	// name is text of its own beside the link.
	topbarLogo = `<a class="navbar-brand" href="/">` + lockupImg + `</a>`
	topbarName = `<span class="brand-name">Publisher console</span>`
)

var pageIcons = []string{
	`<link rel="icon" href="/static/brand/favicon.svg" type="image/svg+xml">`,
	`<link rel="icon" href="/static/brand/favicon-32.png" sizes="32x32" type="image/png">`,
	`<link rel="apple-touch-icon" href="/static/brand/apple-touch-icon.png">`,
}

// mustShowTheTopBarBrand fails the test unless a page links the three icons
// and its top bar shows the logo, linking home, with the console's name as
// separate text. No page may keep the letter mark the logo replaced.
func mustShowTheTopBarBrand(t *testing.T, what, body string) {
	t.Helper()
	mustContain(t, what, body, pageIcons...)
	mustContain(t, what, body, topbarLogo, topbarName)
	mustNotContain(t, what, body, "brand-mark", `">F</a>`)
}

// TestConsole_TheSidebarShowsTheFORALogo opens a page with the sidebar. The
// sidebar starts with the lockup, linking home, and the seal the collapsed
// sidebar shows instead; the console's name and the person's address follow as
// plain text, outside the logo's link. The phone's top bar shows the same logo
// with the name beside it, and the head links the icons.
func TestConsole_TheSidebarShowsTheFORALogo(t *testing.T) {
	f := startConsole(t, verifiedClaims())
	f.signIn(t)
	f.registerBusiness(t)

	body := f.get2(t, web.DomainsPath)
	mustShowTheTopBarBrand(t, "the domains page", body)
	logo := `<a class="brand-logo" href="/">` + lockupImg + sealImg + `</a>`
	start := strings.Index(body, `<div class="sidebar-brand">`)
	end := strings.Index(body, `<button class="sidebar-toggle"`)
	if start < 0 || end < start {
		t.Fatalf("the domains page has no sidebar brand: %s", head(body))
	}
	brand := body[start:end]
	at := strings.Index(brand, logo)
	name := strings.Index(brand, "<strong>Publisher console</strong>")
	address := strings.Index(brand, `<small title="editor@publisher.example">editor@publisher.example</small>`)
	if at < 0 || name < at+len(logo) || address < name {
		t.Fatalf("the sidebar brand is not the logo link followed by the name and the address: %s", brand)
	}
}

// TestConsole_PagesWithoutTheSidebarShowTheFORALogo opens every kind of page
// drawn without the sidebar -- the add-a-domain wizard, a page that says what
// went wrong, the unconfirmed-address page and the signed-out page -- and
// finds the logo, the console's name and the icons on each.
func TestConsole_PagesWithoutTheSidebarShowTheFORALogo(t *testing.T) {
	f := startConsole(t, verifiedClaims())
	f.upstream.endSessionBase = ""
	f.signIn(t)

	wizard := f.get2(t, web.NewDomainPath)
	mustNotContain(t, "the wizard", wizard, `aria-label="Sections"`)
	mustShowTheTopBarBrand(t, "the wizard", wizard)
	mustContain(t, "the wizard", wizard, "editor@publisher.example")

	f.registerBusiness(t)
	status, failure := f.get(t, web.DomainsPath+"/never-registered.example")
	if status != http.StatusNotFound {
		t.Fatalf("an unknown domain = %d, want 404", status)
	}
	mustShowTheTopBarBrand(t, "the not-found page", failure)

	out := f.signOut(t)
	if out.status != http.StatusOK {
		t.Fatalf("sign out = %d, want the signed-out page", out.status)
	}
	mustContain(t, "the signed-out page", out.body, "You are signed out.")
	mustShowTheTopBarBrand(t, "the signed-out page", out.body)

	unconfirmed := verifiedClaims()
	unconfirmed.EmailVerified = false
	u := startConsole(t, unconfirmed)
	u.signIn(t)
	status, verify := u.get(t, web.VerifyEmailPath)
	if status != http.StatusForbidden {
		t.Fatalf("the unconfirmed-address page = %d, want 403", status)
	}
	mustShowTheTopBarBrand(t, "the unconfirmed-address page", verify)
}

// TestConsole_TheBrandFilesAnswerWithoutASession fetches every file the
// layout links for the logo and the icons on a console hostname, with no
// session: each answers 200 as the type a browser needs. A hostname the
// console does not serve and a file it does not have are refused.
func TestConsole_TheBrandFilesAnswerWithoutASession(t *testing.T) {
	f := startConsole(t, verifiedClaims())

	for path, want := range map[string]string{
		"/static/brand/fora-lockup-small-on-dark.svg": "image/svg+xml",
		"/static/brand/fora-mark-small.svg":           "image/svg+xml",
		"/static/brand/favicon.svg":                   "image/svg+xml",
		"/static/brand/favicon-32.png":                "image/png",
		"/static/brand/apple-touch-icon.png":          "image/png",
	} {
		resp := f.doOn(t, f.currentHost(), "", http.MethodGet, path, nil)
		body := readAll(t, resp)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != want || body == "" {
			t.Errorf("GET %s = %d %q (%d bytes), want 200 %s", path, resp.StatusCode,
				resp.Header.Get("Content-Type"), len(body), want)
		}
	}
	if status := f.statusOn(t, secondConsoleHost, "/static/brand/favicon.svg"); status != http.StatusNotFound {
		t.Errorf("the icon on a hostname the console does not serve = %d, want 404", status)
	}
	if status := f.statusOn(t, f.currentHost(), "/static/brand/no-such-file.svg"); status != http.StatusNotFound {
		t.Errorf("a brand file the console does not have = %d, want 404", status)
	}
}

// TestConsole_StaticFilesAnswerWithAValidator fetches the fonts, their licences
// and the stylesheet on a console hostname with no session. Each answers 200 as
// its type, with an ETag and Cache-Control: no-cache, and asking again with
// that ETag is answered 304 with no body, so a browser keeps its copy instead
// of downloading every file on every page. Each ETag is the hash of the file's
// bytes, so a release that changes a file changes its tag, and asking with a
// tag the file does not have -- here another file's, standing in for the one a
// browser kept from an earlier release -- is answered 200 with the whole file
// and its current ETag. A directory and a file the console does not serve --
// the attributes file beside DM Mono's licence among them -- are answered 404.
func TestConsole_StaticFilesAnswerWithAValidator(t *testing.T) {
	f := startConsole(t, verifiedClaims())
	host := f.currentHost()

	tags := map[string]string{}
	answers := map[string]staticAnswer{}
	for path, want := range map[string]string{
		"/static/fonts/instrument-sans/instrument-sans.ttf": "font/ttf",
		"/static/fonts/instrument-sans/OFL.txt":             "text/plain; charset=utf-8",
		"/static/fonts/dm-mono/DMMono-Regular.ttf":          "font/ttf",
		"/static/fonts/dm-mono/DMMono-Medium.ttf":           "font/ttf",
		"/static/fonts/dm-mono/OFL.txt":                     "text/plain; charset=utf-8",
		"/static/console.css":                               "text/css; charset=utf-8",
	} {
		first := f.staticGet(t, host, path, "")
		tag := first.Header.Get("ETag")
		if first.StatusCode != http.StatusOK || first.Header.Get("Content-Type") != want ||
			!strings.HasPrefix(tag, `"`) || first.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("GET %s = %d %q, ETag %q, Cache-Control %q; want 200 %s with a validator", path,
				first.StatusCode, first.Header.Get("Content-Type"), tag, first.Header.Get("Cache-Control"), want)
			continue
		}
		if hashed := contentTag(first.body); tag != hashed {
			t.Errorf("GET %s has ETag %s, want %s, the hash of its bytes", path, tag, hashed)
		}
		again := f.staticGet(t, host, path, tag)
		if again.StatusCode != http.StatusNotModified || again.body != "" {
			t.Errorf("GET %s with its ETag = %d and %d bytes, want 304 and none", path, again.StatusCode, len(again.body))
		}
		tags[tag] = path
		answers[path] = first
	}
	if len(tags) != 6 {
		t.Errorf("six different files share ETags: %v", tags)
	}
	f.staleTagsGetTheWholeFile(t, host, answers)
	for _, path := range []string{"/static/", "/static/brand/", "/static/fonts/dm-mono/.gitattributes"} {
		if status := f.statusOn(t, host, path); status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, status)
		}
	}
}

// staleTagsGetTheWholeFile asks for each file again with another file's ETag,
// which stands in for the one a browser kept from an earlier release. Each
// answer is 200 with the whole file, its type and its current ETag, never 304.
func (f *consoleFixture) staleTagsGetTheWholeFile(t *testing.T, host string, answers map[string]staticAnswer) {
	t.Helper()
	paths := slices.Sorted(maps.Keys(answers))
	if len(paths) < 2 {
		t.Fatalf("only %d static files answered, so none can be asked for with another's ETag", len(paths))
	}
	for i, path := range paths {
		first := answers[path]
		other := answers[paths[(i+1)%len(paths)]].Header.Get("ETag")
		stale := f.staticGet(t, host, path, other)
		if stale.StatusCode != http.StatusOK || stale.Header.Get("ETag") != first.Header.Get("ETag") ||
			stale.Header.Get("Content-Type") != first.Header.Get("Content-Type") || stale.body != first.body {
			t.Errorf("GET %s with another file's ETag = %d %q, ETag %q, %d bytes; want 200 %q, ETag %q and its %d bytes",
				path, stale.StatusCode, stale.Header.Get("Content-Type"), stale.Header.Get("ETag"), len(stale.body),
				first.Header.Get("Content-Type"), first.Header.Get("ETag"), len(first.body))
		}
	}
}

// contentTag is the ETag the console gives a static file, the hash of its
// bytes: the first 16 bytes of their sha256, in hex and in quotes.
func contentTag(body string) string {
	sum := sha256.Sum256([]byte(body))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// staticAnswer is one static response, its body read.
type staticAnswer struct {
	*http.Response
	body string
}

// staticGet fetches path on host, with If-None-Match set to tag when tag is
// not empty.
func (f *consoleFixture) staticGet(t *testing.T, host, path, tag string) staticAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.originOn(host)+path, http.NoBody)
	if err != nil {
		t.Fatalf("build GET %s: %v", path, err)
	}
	if tag != "" {
		req.Header.Set("If-None-Match", tag)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return staticAnswer{Response: resp, body: readAll(t, resp)}
}
