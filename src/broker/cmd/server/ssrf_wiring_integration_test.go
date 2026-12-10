package main

// SSRF-guard WIRING regression test for every broker collaborator that dials an
// address the broker did not choose: the shared well-known endpoint resolver,
// the offer Verifier, the registry health refresher's probe client, and the
// Broker->Exchange relay client.
//
// The SSRF guard is SDK-owned (sdk/go/resolvers): its dial-time address, scheme
// and redirect refusal is proven in the SDK's own real-dial suite, NOT here --
// there is no app-local primitive to re-test. This test pins ONLY the WIRING
// contract the broker owns: each production builder constructs its client from
// the SDK factory rather than a bare http.Client. The two legs whose client a
// builder returns, the health probe and the relay, are also sent two requests.
// One goes to a loopback peer over https, which the scheme guard admits, and
// must fail with the address guard's refusal. The other goes over plain http
// and must fail with the scheme guard's refusal before anything is dialled. A
// client built with either guard switched off, by the SDK's environment opt-outs
// or by any other route, fails the test. The resolver and the Verifier hide
// their client, so for them the test checks only that the builder runs.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// assertGuardedClient fails unless c carries the two things the SDK guarded
// factory installs and a bare &http.Client cannot have: a Transport of its own
// (the dial-time address check) and a redirect policy (so a 302 cannot walk the
// request onto an address the first hop was refused for). Asserting both is what
// makes this a guard check rather than a non-nil check -- the previous version
// of this test passed against any client at all.
func assertGuardedClient(t *testing.T, name string, c *http.Client) {
	t.Helper()
	if c == nil {
		t.Fatalf("%s returned a nil client", name)
	}
	assertAddressGuardArmed(t, name, c)
	assertSchemeGuardArmed(t, c)
	if c.Transport == nil {
		t.Errorf("%s has no Transport, so it dials through http.DefaultTransport with no address guard", name)
	}
	if c.Transport == http.DefaultTransport {
		t.Errorf("%s dials through http.DefaultTransport, which carries no address or scheme guard", name)
	}
	if c.CheckRedirect == nil {
		t.Errorf("%s has no redirect policy, so a redirect can reach an address the first hop was refused for", name)
	}
}

// assertAddressGuardArmed sends c one request to a loopback peer over https and
// fails unless the address guard refuses the dial. https passes the scheme guard,
// so the address guard is the only thing that can refuse it.
func assertAddressGuardArmed(t *testing.T, name string, c *http.Client) {
	t.Helper()
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Errorf("%s reached a loopback peer", name)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(peer.Close)
	testutil.AssertGetRefusedByAddressGuard(t, c, peer.URL, peer)
}

// assertSchemeGuardArmed sends c one request over plain http and fails unless
// the scheme guard refuses it before anything is dialled. The host is reserved
// and never resolves, so a client without the scheme guard fails on the dial
// instead, with an error that is not the scheme guard's.
func assertSchemeGuardArmed(t *testing.T, c *http.Client) {
	t.Helper()
	testutil.AssertGetRefusedBySchemeGuard(t, c, "http://example.invalid/")
}

// TestBrokerWiring_BuildersUseSDKGuardedClient pins that the production wiring
// builders construct their fetch client from the SDK guarded factory. The
// resolver and the Verifier are only built; the probe client is also sent a
// request the address guard must refuse.
func TestBrokerWiring_BuildersUseSDKGuardedClient(t *testing.T) {
	if resolver := newDiscoveryEndpointResolver(); resolver == nil {
		t.Fatal("newDiscoveryEndpointResolver returned a nil resolver")
	}
	// Constructs the offer Verifier over the SDK guarded client; a panic-free
	// build is the wiring contract this pins.
	_ = newOfferVerifier(clock.System{})

	// The health probe is the leg that was wired to a bare client: it dials the
	// address an exchange advertises about itself, and its verdict decides
	// whether that exchange is routed to at all.
	assertGuardedClient(t, "newHealthProbeClient", newHealthProbeClient())
}

// TestBrokerWiring_RelayClientIsGuarded pins the outbound relay leg. The
// execute relay reads its admission off the row it fetched by DOMAIN and then
// POSTs the agent's signed offer to whatever that exchange's own well-known
// advertises, so nothing operator-written bounds the dial target. The SDK's host
// anchoring deliberately leaves the scheme to the transport, which makes the
// guarded transport the only thing keeping a signed offer off a plaintext leg.
//
// Driven through the key-absent branch: with no relay key on disk the builder
// still returns the client the pool will dial through, which is the wiring under
// test here. The signed branch wraps that same transport.
func TestBrokerWiring_RelayClientIsGuarded(t *testing.T) {
	t.Setenv("BROKER_RELAY_KEY_FILE", t.TempDir()+"/absent-broker-key.json")

	client, key, err := newRelayHTTPClient(testutil.DiscardLogger(), "broker.example")
	if err != nil {
		t.Fatalf("newRelayHTTPClient: %v", err)
	}
	if key != nil {
		t.Fatalf("expected no relay key from an absent key file, got %v", key)
	}
	assertGuardedClient(t, "newRelayHTTPClient", client)
}
