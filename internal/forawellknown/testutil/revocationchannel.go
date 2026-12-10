package testutil

import (
	"net/http"
	"net/url"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
)

// AdvertisedRevocationList walks the discovery leg from a producer's key
// directory to the revocation list it advertises, on the producer that get
// answers for. It reads the key directory at forawellknown.WBAPath and parses it
// with forawellknown.ParseWBA, which applies the directory schema and the
// protocol's field rules, and requires its revocation_url to be exactly wantURL.
// It then reads the path of that URL from the same producer and requires a 200
// under wantMediaType whose body forawellknown.ParseRevocation accepts, and
// returns that list. It does not check the directory's own media type, or that
// the keys the directory lists signed its response, which a consumer's reader
// also requires.
//
// The comparison is exact because a producer derives the URL from its own
// directory origin and the route it mounts the list at
// (forawellknown.RevocationURL), so any other value names an address the
// producer does not serve. Reading the advertised path back from the producer
// that advertised it shows the route behind the URL is really there.
//
// get answers one GET of path with the response's status, Content-Type and body.
func AdvertisedRevocationList(
	tb testing.TB,
	get func(path string) (status int, contentType string, body []byte),
	wantURL, wantMediaType string,
) *forawellknown.RevocationList {
	tb.Helper()
	status, _, body := get(forawellknown.WBAPath)
	if status != http.StatusOK {
		tb.Fatalf("key directory %s: status %d, want 200", forawellknown.WBAPath, status)
	}
	directory, err := forawellknown.ParseWBA(body)
	if err != nil {
		tb.Fatalf("key directory: %v", err)
	}
	if got := directory.GetRevocationUrl(); got != wantURL {
		tb.Fatalf("key directory advertises revocation_url %q, want %q", got, wantURL)
	}
	advertised, err := url.Parse(directory.GetRevocationUrl())
	if err != nil {
		tb.Fatalf("revocation_url %q: %v", directory.GetRevocationUrl(), err)
	}
	status, mediaType, body := get(advertised.Path)
	if status != http.StatusOK {
		tb.Fatalf("advertised revocation list %s: status %d, want 200", advertised.Path, status)
	}
	if mediaType != wantMediaType {
		tb.Fatalf("advertised revocation list: Content-Type %q, want %q", mediaType, wantMediaType)
	}
	list, err := forawellknown.ParseRevocation(body)
	if err != nil {
		tb.Fatalf("advertised revocation list: %v", err)
	}
	return list
}
