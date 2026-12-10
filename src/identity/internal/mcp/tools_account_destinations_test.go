//go:build integration

package mcp_test

import (
	"strings"
	"testing"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/app"
)

// With no Exchange allowlist, an agent may name any Exchange. What still stands
// between the agent and an Exchange is the protocol's version contract and the
// guarded fetch, and both are asserted here through fora_register.

// TestRegister_AcceptsAManifestOfTheSameMajorWithAnotherMinor is the accepting
// half of the version contract: a manifest of this build's major version and
// another minor is read, and the registration is sent. The refusing half, an
// unsupported major, is TestRegister_TellsTheAgentARefusedManifestVersionIsAVerdict.
func TestRegister_AcceptsAManifestOfTheSameMajorWithAnotherMinor(t *testing.T) {
	f := newFixture(t)
	major, _, _ := strings.Cut(helpers.ProtocolVersion, ".")
	f.exchange.setManifestVer(major + ".99")
	a := f.provision(t, "dev-one")

	callTool[map[string]any](t, f.connect(t, a.Token), "fora_register", registerArgs(t, f))

	if len(f.exchange.Calls()) == 0 {
		t.Fatalf("a manifest of version %s.99 was accepted but no Register reached the Exchange", major)
	}
}

// TestRegister_RefusesAnExchangeAtAPrivateAddressUnderTheGuard runs the service
// with the SDK's address guard on, as a deployment runs it. The Exchange the agent
// names listens on a loopback address, which the guard refuses: the call fails
// and the Exchange receives nothing.
func TestRegister_RefusesAnExchangeAtAPrivateAddressUnderTheGuard(t *testing.T) {
	f := newBoundedFixture(t, func(*app.MCPConfig, peerSet) {
		armAddressGuard(t)
	})
	a := f.provision(t, "dev-one")

	msg := callToolErr(t, f.connect(t, a.Token), "fora_register", registerArgs(t, f))

	if msg == "" {
		t.Fatal("a registration went ahead at an Exchange on a private address")
	}
	testutil.AssertAddressGuardRefusalText(t, msg, f.exchange.srv)
	if n := len(f.exchange.Calls()); n != 0 {
		t.Errorf("the Exchange on a private address received %d calls, want none", n)
	}
}
