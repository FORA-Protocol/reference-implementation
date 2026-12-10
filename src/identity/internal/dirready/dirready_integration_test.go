//go:build integration

package dirready_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"
)

// The server answers the first handshake half a second after the guarded
// client's Timeout; the test client has that Timeout and no handshake timeout.
// Await succeeds, over one handshake. Integration-tagged because the test waits
// that long.
func TestAwait_HoldsOneSlowHandshakePastTheGuardedClientTimeout(t *testing.T) {
	guardedTimeout := resolvers.NewGuardedClientFromEnv().Timeout
	if guardedTimeout <= 0 {
		t.Fatalf("the guarded client has no Timeout (%s); this test would prove nothing", guardedTimeout)
	}
	hold := guardedTimeout + 500*time.Millisecond
	var handshakes atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveDirectory(t, w, r)
	}))
	srv.TLS = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		if handshakes.Add(1) == 1 {
			time.Sleep(hold)
		}
		return &srv.TLS.Certificates[0], nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	tr := transportTo(t, srv)
	tr.TLSHandshakeTimeout = 0
	client := &http.Client{Transport: tr, Timeout: guardedTimeout}

	if err := newChecker(t, client, hold+5*time.Second).Await(t.Context(), agentHost); err != nil {
		t.Fatalf("Await: %v", err)
	}
	if got := handshakes.Load(); got != 1 {
		t.Errorf("handshakes = %d, want 1: the one slow handshake held, and the verifiers' read reused its connection", got)
	}
}
