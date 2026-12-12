package metrics_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metrics"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

func scrape(t *testing.T, m *metrics.Exchange) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, metrics.Path, http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, want 200", rec.Code)
	}
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatalf("read scrape: %v", err)
	}
	return string(body)
}

func requireLines(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(body, line+"\n") {
			t.Errorf("scrape lacks %q", line)
		}
	}
}

// Every labelled series exists at zero before the first push, so rate() and
// dashboards see it from the start; the runtime and process collectors are
// served alongside.
func TestNew_ServesEverySeriesAtZero(t *testing.T) {
	body := scrape(t, metrics.New())
	requireLines(t, body,
		`fora_exchange_catalog_push_requests_total{result="accepted"} 0`,
		`fora_exchange_catalog_push_requests_total{result="rejected"} 0`,
		`fora_exchange_catalog_push_requests_total{result="error"} 0`,
		`fora_exchange_catalog_push_requests_total{result="canceled"} 0`,
		`fora_exchange_catalog_push_entries_total{result="accepted"} 0`,
		`fora_exchange_catalog_push_entries_total{result="rejected"} 0`,
		`fora_exchange_catalog_push_duration_seconds_count{phase="validate"} 0`,
		`fora_exchange_catalog_push_duration_seconds_count{phase="wait"} 0`,
		`fora_exchange_catalog_push_duration_seconds_count{phase="persist"} 0`,
		`fora_exchange_catalog_push_duration_seconds_count{phase="rebuild"} 0`,
		`fora_exchange_catalog_push_duration_seconds_count{phase="total"} 0`,
		`fora_exchange_catalog_push_in_flight 0`,
		`fora_exchange_catalog_snapshot_rows 0`,
		`fora_exchange_catalog_snapshot_rebuild_duration_seconds_count{trigger="bootstrap"} 0`,
		`fora_exchange_catalog_snapshot_rebuild_duration_seconds_count{trigger="push"} 0`,
	)
	for _, name := range []string{"go_goroutines", "process_cpu_seconds_total"} {
		if !strings.Contains(body, "\n"+name+" ") {
			t.Errorf("scrape lacks the %s runtime metric", name)
		}
	}
}

// The service's reports land in the series the issue's queries read.
func TestExchange_CountsWhatTheServiceReports(t *testing.T) {
	m := metrics.New()
	m.ObserveSnapshot(service.SnapshotTriggerBootstrap, 3*time.Second, 1000)

	m.PushStarted()
	m.PushStarted()
	requireLines(t, scrape(t, m), `fora_exchange_catalog_push_in_flight 2`)

	m.ObservePushPhase(service.PushPhaseTotal, 45*time.Second)
	m.ObserveSnapshot(service.SnapshotTriggerPush, 20*time.Millisecond, 1256)
	m.PushFinished(service.PushResultAccepted, 256, 0)
	m.PushFinished(service.PushResultRejected, 0, 3)

	requireLines(t, scrape(t, m),
		`fora_exchange_catalog_push_in_flight 0`,
		`fora_exchange_catalog_push_requests_total{result="accepted"} 1`,
		`fora_exchange_catalog_push_requests_total{result="rejected"} 1`,
		`fora_exchange_catalog_push_entries_total{result="accepted"} 256`,
		`fora_exchange_catalog_push_entries_total{result="rejected"} 3`,
		`fora_exchange_catalog_push_duration_seconds_bucket{phase="total",le="30"} 0`,
		`fora_exchange_catalog_push_duration_seconds_bucket{phase="total",le="60"} 1`,
		`fora_exchange_catalog_push_duration_seconds_bucket{phase="total",le="120"} 1`,
		`fora_exchange_catalog_snapshot_rows 1256`,
		`fora_exchange_catalog_snapshot_rebuild_duration_seconds_count{trigger="bootstrap"} 1`,
		`fora_exchange_catalog_snapshot_rebuild_duration_seconds_count{trigger="push"} 1`,
	)
}
