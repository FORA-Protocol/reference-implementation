package forawellknown_test

import (
	"errors"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
)

// A well-known document is read over https only. Its address is https for a
// bare host and for a host:port, and an origin named with the http scheme has
// no address: it is refused before anything could be dialled. That a service
// then reads the document over https, with the SDK's guard on, is the e2e
// suite's tests/e2e/harness/test_https_only.py.
func TestManifestURL_IsHTTPSAndRefusesAPlaintextOrigin(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{
		"publisher.example":         "https://publisher.example/.well-known/fora.json",
		"publisher.example:8443":    "https://publisher.example:8443/.well-known/fora.json",
		"https://publisher.example": "https://publisher.example/.well-known/fora.json",
	} {
		got, err := forawellknown.ManifestURL(host)
		if err != nil || got != want {
			t.Errorf("ManifestURL(%q) = %q, %v; want %q", host, got, err, want)
		}
	}
	if got, err := forawellknown.ManifestURL("http://publisher.example"); !errors.Is(err, forawellknown.ErrInvalidHost) {
		t.Fatalf("ManifestURL(http://publisher.example) = %q, %v; want ErrInvalidHost", got, err)
	}
}

// HostOf fetches nothing, so it names the host of a reference under any scheme:
// the https rule belongs to the fetch, not to the comparison of two hosts.
func TestHostOf_AcceptsAnyScheme(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"http://agent.example/x", "https://agent.example", "agent.example"} {
		got, err := forawellknown.HostOf(ref)
		if err != nil || got != "agent.example" {
			t.Errorf("HostOf(%q) = %q, %v; want agent.example", ref, got, err)
		}
	}
}
