//go:build integration

package transport_test

import (
	"io"
	"net/http"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/oauthserver"
)

// The sign-in tier that runs the real upstream client, the one cmd/server builds
// with oidcup.New, against testutil's OIDC provider. The fake upstream hands the
// callback claims as Go values. This tier hands it a signed ID token that the
// client verifies and decodes, so a test chooses the token a provider would
// actually send, including one that leaves claims out.

// providerClientID is the identity service's client at the provider, and so the
// audience of every token these tests have the provider issue.
const providerClientID = "identity-client"

// newProviderFixture wires the fixture to provider through the real client. The
// callback address registered with the provider is the configured issuer's, as
// cmd/server registers it, so the provider sends the browser back to an address
// on flowIssuer. driveProvider reads the code and state from that address, and
// the fixture delivers them to the test server.
func newProviderFixture(t *testing.T, provider *testutil.OIDCProvider, opts authServerOpts) *authFixture {
	t.Helper()
	up := provider.ClientFor(t, providerClientID, flowIssuer+oauthserver.CallbackPath)
	return buildAuthFixture(t, up, driveProvider, opts)
}

// driveProvider is the browser at the provider. It opens the authorize address
// the identity service sent it to and returns the code and state the provider
// sends it back with. The provider signs the person in at once, as a provider
// does for someone who already has a session there.
func driveProvider(t *testing.T, authorizeLoc string) (string, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, authorizeLoc, nil)
	if err != nil {
		t.Fatalf("provider authorize request: %v", err)
	}
	resp, err := newFlowClient(false).Do(req)
	if err != nil {
		t.Fatalf("provider authorize: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	back := mustParseURL(t, resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || !sameEndpoint(back, mustParseURL(t, flowIssuer+oauthserver.CallbackPath)) {
		t.Fatalf("provider authorize = %d to %q, want 302 back to the identity service's callback",
			resp.StatusCode, back)
	}
	q := back.Query()
	return q.Get("code"), q.Get("state")
}
