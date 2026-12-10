package httptesttls_test

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/httptesttls"
)

// TestEveryServerPresentsTheCertificateRootsHolds checks the standard-library
// detail this package depends on: two httptest TLS servers present one
// certificate, so one client trusting it reaches both. The tests that read
// several origins through one client depend on it, and it is checked here, once,
// rather than assumed by each of them.
func TestEveryServerPresentsTheCertificateRootsHolds(t *testing.T) {
	t.Parallel()
	client := httptesttls.Client(5 * time.Second)
	for range 2 {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(srv.Close)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("httptesttls.Client cannot reach a second httptest TLS server: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("status %d, want %d", resp.StatusCode, http.StatusNoContent)
		}
	}
}

// TestPEMIsTheCertificateRootsHolds checks that the PEM bundle verifies a
// served certificate exactly as Roots does.
func TestPEMIsTheCertificateRootsHolds(t *testing.T) {
	t.Parallel()
	block, rest := pem.Decode(httptesttls.PEM())
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("PEM is not exactly one CERTIFICATE block: %q", httptesttls.PEM())
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	opts := x509.VerifyOptions{Roots: pool, DNSName: "example.com"}
	if _, err := cert.Verify(opts); err != nil {
		t.Fatalf("the PEM certificate does not verify for example.com against itself: %v", err)
	}
	if !httptesttls.Roots().Equal(pool) {
		t.Fatal("the PEM certificate is not the one Roots holds")
	}
}
