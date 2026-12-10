package pagefetch

import (
	"net/http"
	"strings"
	"testing"
)

// offlineFetcher builds a fetcher that reaches no network.
func offlineFetcher(t *testing.T) *Fetcher {
	t.Helper()
	f, err := New(noopDoer{}, Limits{})
	if err != nil {
		t.Fatalf("new fetcher: %v", err)
	}
	return f
}

// A robots.txt written before the site moved to https still names its sitemap
// as http, and the site answers that address with a redirect. The guarded
// client dials https only, so the pointer is asked for over https rather than
// refused: the Guardian names both of its sitemaps that way.
func TestAnHTTPPointerIsAskedForOverHTTPS(t *testing.T) {
	f := offlineFetcher(t)
	address, warning, ok := f.readable("http://www.theguardian.com/sitemaps/news.xml", "theguardian.com", "a sitemap")
	if !ok {
		t.Fatalf("the pointer was refused: %s", warning)
	}
	if address != "https://www.theguardian.com/sitemaps/news.xml" {
		t.Fatalf("address = %q, want the https form of the same address", address)
	}
}

// A site is read over https only, whatever host it is on: a pointer on a
// host:port is asked for over https too, never over the plaintext it names.
func TestAnHTTPPointerOnAPortIsAskedForOverHTTPS(t *testing.T) {
	f := offlineFetcher(t)
	address, _, ok := f.readable("http://127.0.0.1:8080/sitemap.xml", "127.0.0.1:8080", "a sitemap")
	if !ok {
		t.Fatal("the pointer was refused")
	}
	if address != "https://127.0.0.1:8080/sitemap.xml" {
		t.Fatalf("address = %q, want the https form of the same address", address)
	}
}

// Only http rises. An https pointer is never lowered.
func TestAnHTTPSPointerIsNeverLowered(t *testing.T) {
	f := offlineFetcher(t)
	address, _, ok := f.readable("https://x.example/sitemap.xml", "x.example", "a sitemap")
	if !ok {
		t.Fatal("the pointer was refused")
	}
	if address != "https://x.example/sitemap.xml" {
		t.Fatalf("address = %q, want it untouched", address)
	}
}

// The upgrade never reaches a pointer at another host: that one is refused
// before the scheme is considered at all.
func TestAPointerAtAnotherHostIsStillRefused(t *testing.T) {
	f := offlineFetcher(t)
	if _, warning, ok := f.readable("http://elsewhere.example/sitemap.xml", "x.example", "a sitemap"); ok {
		t.Fatal("a pointer at another host was accepted")
	} else if warning == "" {
		t.Fatal("no warning explaining the refusal")
	}
}

// Credentials in a pointer are refused, and never carried into the upgraded
// address either.
func TestAPointerCarryingCredentialsIsRefused(t *testing.T) {
	f := offlineFetcher(t)
	_, warning, ok := f.readable("http://user:secret@x.example/sitemap.xml", "x.example", "a sitemap")
	if ok {
		t.Fatal("a pointer carrying credentials was accepted")
	}
	if warning == "" {
		t.Fatal("no warning explaining the refusal")
	}
	if strings.Contains(warning, "secret") {
		t.Fatalf("the password was repeated back: %q", warning)
	}
}

// A visitor's http address is asked for over https with nothing else changed,
// and an https address is fetched exactly as written.
func TestAVisitorsAddressChangesOnlyItsScheme(t *testing.T) {
	for given, want := range map[string]string{
		"http://x.example/a%2Fb?q=a b":    "https://x.example/a%2Fb?q=a b",
		"HTTP://x.example/a":              "https://x.example/a",
		"http://x.example:8443/a/b?c=d#e": "https://x.example:8443/a/b?c=d#e",
		"https://x.example/a%2Fb?q=a b":   "https://x.example/a%2Fb?q=a b",
	} {
		if got := httpsForm(given); got != want {
			t.Errorf("httpsForm(%q) = %q, want %q", given, got, want)
		}
	}
}

// A site that redirects its https address to the http form of the same
// address is not asked again: the https form of the redirect is where the
// request started.
func TestARedirectToTheSameAddressOverHTTPIsNotFollowed(t *testing.T) {
	if next, ok := sameSiteRedirect("https://x.example/a", "http://x.example/a"); ok {
		t.Fatalf("the redirect was followed to %q", next)
	}
	next, ok := sameSiteRedirect("https://x.example/", "http://www.x.example/")
	if !ok || next != "https://www.x.example/" {
		t.Fatalf("sameSiteRedirect = %q, %v; want the www form over https", next, ok)
	}
}

// noopDoer stands in for the guarded client: these tests reach no network.
type noopDoer struct{}

func (noopDoer) Do(*http.Request) (*http.Response, error) { panic("no request is made") }
