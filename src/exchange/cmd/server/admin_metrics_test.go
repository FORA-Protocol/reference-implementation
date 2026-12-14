package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	audiencetest "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/foraaudience/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metrics"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// TestMetricsServedBehindTheAdminAllowlist mounts the metrics route on the
// admin listener the way run() does and checks that it serves the Exchange's
// metrics to an allowed address, refuses any other address, and answers only
// GET. That it is absent from the public listener is TestAdminRoutesReturn404's.
func TestMetricsServedBehindTheAdminAllowlist(t *testing.T) {
	t.Setenv("ADMIN_ALLOWED_CIDRS", "192.0.2.0/24")
	logger := slog.New(slog.DiscardHandler)
	h, err := buildAdminHandler(logger, nil, nil, audiencetest.MustInterceptor(t, "exchange.example"),
		[]transport.AdminRoute{metricsRoute(metrics.New())})
	if err != nil {
		t.Fatalf("build admin handler: %v", err)
	}
	serve := func(method, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, metrics.Path, http.NoBody)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	allowed := serve(http.MethodGet, "192.0.2.10:40000")
	body, _ := io.ReadAll(allowed.Body)
	if allowed.Code != http.StatusOK || !strings.Contains(string(body), "fora_exchange_catalog_push_requests_total") {
		t.Fatalf("allowed scrape: status %d, body without the catalog metrics:\n%s", allowed.Code, body)
	}
	if got := serve(http.MethodGet, "198.51.100.7:40000").Code; got != http.StatusForbidden {
		t.Fatalf("scrape from outside ADMIN_ALLOWED_CIDRS: status %d, want 403", got)
	}
	if got := serve(http.MethodPost, "192.0.2.10:40000").Code; got != http.StatusMethodNotAllowed {
		t.Fatalf("POST to the metrics path: status %d, want 405", got)
	}
}
