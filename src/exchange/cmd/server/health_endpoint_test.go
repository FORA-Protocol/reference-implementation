package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// TestManifestNamesTheLiveHealthRoute drives what a Broker does with this
// Exchange's manifest: read health_endpoint out of /.well-known/fora.json and
// GET exactly that URL. A Broker routes only to an Exchange it judges to be
// answering, and the protocol says the manifest is where it learns which URL to
// ask. An Exchange that publishes no health endpoint, one naming a route it
// does not serve, or one a Broker would refuse to read over plaintext, is
// judged by a weaker signal or not at all.
//
// The server listens over TLS before the mux is built, so EXCHANGE_PUBLIC_ORIGIN
// can name the https address the test actually dials, read through the boot's
// own settings reader. The test checks the published value is that origin plus
// the health route, then asks the server for the published path, so no path of
// the test's own is joined on.
func TestManifestNamesTheLiveHealthRoute(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	origin := "https://" + ln.Addr().String()
	t.Setenv("EXCHANGE_PUBLIC_ORIGIN", origin)
	t.Setenv("EXCHANGE_DOMAIN", "")
	t.Setenv("EXCHANGE_REGISTRATION_SCHEMA", "")
	t.Setenv("EXCHANGE_TERMS_URI", "")
	t.Setenv("EXCHANGE_TERMS_DIGEST", "")

	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: buildPublicMux(t, muxDeps{})}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	m, _ := testutil.FetchManifestWith(t, srv.Client(), srv.URL, forawellknown.RoleExchange)
	health := m.GetHealthEndpoint()
	if want := origin + healthzPath; health != want {
		t.Fatalf("health_endpoint = %q, want %q (the liveness route on the https public origin)", health, want)
	}

	if status := statusOf(t, srv, strings.TrimPrefix(health, srv.URL)); status != http.StatusOK {
		t.Errorf("GET %s = %d, want 200 — the manifest names a health check this Exchange does not answer",
			health, status)
	}
}
