package testutil_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// TestLoopbackTransport_ReachesLoopbackPeersOverHTTPAndHTTPS pins what the
// transport's doc promises: an httptest peer on loopback answers through it
// over plain http and over https, where the TLS server's certificate is
// verified rather than skipped.
func TestLoopbackTransport_ReachesLoopbackPeersOverHTTPAndHTTPS(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "reached")
	})
	for name, start := range map[string]func(http.Handler) *httptest.Server{
		"http":  httptest.NewServer,
		"https": httptest.NewTLSServer,
	} {
		t.Run(name, func(t *testing.T) {
			srv := start(handler)
			t.Cleanup(srv.Close)
			client := &http.Client{Transport: testutil.LoopbackTransport(t)}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("GET %s through the loopback transport: %v", srv.URL, err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil || string(body) != "reached" {
				t.Fatalf("body = %q, %v; want %q", body, err, "reached")
			}
		})
	}
}
