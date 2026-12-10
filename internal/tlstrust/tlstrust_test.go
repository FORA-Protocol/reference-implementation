package tlstrust

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/httptesttls"
)

// The transport TransportTrusting returns trusts the certificates of the CA
// file and nothing else: its pool equals a pool of exactly those
// certificates. CertPool.Equal also compares whether a pool starts from the
// system roots, so a pool of the system roots plus the file fails here.
func TestTransportTrustingTrustsTheCAFileAlone(t *testing.T) {
	t.Parallel()
	roots, err := CARootsFile(httptesttls.CAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := TransportTrusting(roots).TLSClientConfig.RootCAs; !got.Equal(httptesttls.Roots()) {
		t.Fatal("the transport's roots are not exactly the CA file's certificates")
	}
}
