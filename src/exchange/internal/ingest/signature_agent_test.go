package ingest_test

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/ingest"
)

// TestSignatureAgentFor_IsTheContributorsHTTPSOrigin: a push names
// https://<kid> as its Signature-Agent, and a kid that does not make an https
// origin on its own is refused before anything is signed.
func TestSignatureAgentFor_IsTheContributorsHTTPSOrigin(t *testing.T) {
	t.Parallel()
	for kid, want := range map[string]string{
		"catalog-contributor.example":      "https://catalog-contributor.example",
		"catalog-contributor.example:8443": "https://catalog-contributor.example:8443",
	} {
		got, err := ingest.SignatureAgentFor(kid)
		if err != nil || got != want {
			t.Errorf("SignatureAgentFor(%q) = %q, %v; want %q", kid, got, err, want)
		}
	}
	for _, kid := range []string{
		"Catalog-Contributor.example",
		"catalog-contributor.example/keys",
		"catalog-contributor.example:443",
		"",
	} {
		if got, err := ingest.SignatureAgentFor(kid); err == nil {
			t.Errorf("SignatureAgentFor(%q) = %q, want a refusal", kid, got)
		}
	}
}
