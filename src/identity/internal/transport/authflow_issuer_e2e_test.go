//go:build integration

package transport_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/oauthserver"
)

// The authorization server names itself on every authorization response (RFC
// 9207). A client that reads authorization_response_iss_parameter_supported
// from the metadata document rejects any authorization response without iss,
// and it compares a present iss with the issuer it recorded from that document,
// character for character. These tests drive both halves through the public
// routes. Each refusal redirect is checked where its own test drives it,
// through clientRedirectQuery.

// authServerMetadata is the part of the RFC 8414 document these tests read. The
// flag decodes into a bool, so a quoted "true" fails to decode instead of
// passing as a truthy string, and an absent flag reads as false.
type authServerMetadata struct {
	Issuer                string `json:"issuer"`
	IssParameterSupported bool   `json:"authorization_response_iss_parameter_supported"`
}

// metadata fetches the authorization-server metadata document from its public
// route, as a client does before it starts an authorization request.
func (f *authFixture) metadata(t *testing.T) authServerMetadata {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, f.srv.URL+oauthserver.MetadataPath, nil)
	r := f.do(t, req)
	if r.status != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200", oauthserver.MetadataPath, r.status)
	}
	var md authServerMetadata
	if err := json.Unmarshal(r.body, &md); err != nil {
		t.Fatalf("decode metadata %s: %v", r.body, err)
	}
	return md
}

// TestAuthFlow_MetadataAdvertisesIssParameter holds the metadata document to the
// part of RFC 9207 a client reads before it redirects anyone: the issuer it will
// record, and the flag that makes it reject a response without iss.
func TestAuthFlow_MetadataAdvertisesIssParameter(t *testing.T) {
	f := newAuthFixture(t)
	md := f.metadata(t)
	if md.Issuer != flowIssuer {
		t.Errorf("metadata issuer = %q, want the configured issuer %q", md.Issuer, flowIssuer)
	}
	if !md.IssParameterSupported {
		t.Error("metadata does not advertise authorization_response_iss_parameter_supported: true")
	}
}
