package main

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// brokerURLRefusal is the identity.exit error for a Broker URL that is not an
// https origin, word for word: src/identity/CONFIGURATION.md quotes it whole.
const brokerURLRefusal = "mcp config: IDENTITY_MCP_BROKER_URL must be an https origin, " +
	"https://host or https://host:port with a lowercase host, no path, no credentials and no :443"

// requiredBrokerURL is a Broker URL the boot accepts, for a boot that must get
// past the check. Nothing is dialled: each such boot stops later.
const requiredBrokerURL = "https://broker.example"

// TestBoot_RefusesABrokerURLThatIsNotAnHTTPSOrigin drives the service's own
// main() with IDENTITY_MCP_BROKER_URL unset, blank, plain http, with a path
// and with credentials. Every agent's signed discovery goes to that address,
// so each boot must stop with identity.exit naming the setting and never the
// value, before it connects to anything: no IDENTITY_DSN is set, so a boot
// that got past the check would stop on the database instead. With an https
// origin the same boot gets past the check and stops on the database, which
// shows the refusal is the Broker URL's.
func TestBoot_RefusesABrokerURLThatIsNotAnHTTPSOrigin(t *testing.T) {
	t.Parallel()
	credentials := "https://u:" + runhttptest.RefusedPassword + "@broker.example"
	for name, tc := range map[string]struct {
		value string
		// hidden is the refused value the log must not carry; "" when the
		// value is unset or blank.
		hidden string
	}{
		"unset":       {"", ""},
		"blank":       {"   ", ""},
		"plain http":  {"http://broker:8082", "http://broker:8082"},
		"a path":      {"https://broker.example/fora", "https://broker.example/fora"},
		"credentials": {credentials, credentials},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stop := testutil.AssertRefusedBeforeDatabase(t, identityBoot,
				testutil.Refusal{Named: []string{brokerURLRefusal}, Value: tc.hidden},
				"IDENTITY_MCP_BROKER_URL="+tc.value)
			if stop.Err != brokerURLRefusal {
				t.Fatalf("identity.exit err = %q, want %q", stop.Err, brokerURLRefusal)
			}
		})
	}

	testutil.AssertStoppedAtDatabase(t, identityBoot)
}
