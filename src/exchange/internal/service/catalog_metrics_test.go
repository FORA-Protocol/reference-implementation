package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// finishedPush is one PushFinished call a recordingMetrics saw.
type finishedPush struct {
	result   service.PushResult
	accepted int
	rejected int
}

// observedSnapshot is one ObserveSnapshot call a recordingMetrics saw.
type observedSnapshot struct {
	trigger service.SnapshotTrigger
	rows    int
}

// recordingMetrics is a service.CatalogMetrics that keeps every call, so a
// test can assert what a push or a bootstrap reported.
type recordingMetrics struct {
	mu        sync.Mutex
	inFlight  int
	finished  []finishedPush
	phases    []service.PushPhase
	snapshots []observedSnapshot
}

func (r *recordingMetrics) PushStarted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inFlight++
}

func (r *recordingMetrics) PushFinished(result service.PushResult, accepted, rejected int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inFlight--
	r.finished = append(r.finished, finishedPush{result: result, accepted: accepted, rejected: rejected})
}

func (r *recordingMetrics) ObservePushPhase(phase service.PushPhase, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.phases = append(r.phases, phase)
}

func (r *recordingMetrics) ObserveSnapshot(trigger service.SnapshotTrigger, _ time.Duration, rows int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshots = append(r.snapshots, observedSnapshot{trigger: trigger, rows: rows})
}

// lastPush returns the one push the recorder saw, failing the test unless it
// saw exactly one and the in-flight count is back to zero.
func (r *recordingMetrics) lastPush(t *testing.T) finishedPush {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.finished) != 1 {
		t.Fatalf("PushFinished called %d times, want once", len(r.finished))
	}
	if r.inFlight != 0 {
		t.Fatalf("in-flight = %d after the push, want 0", r.inFlight)
	}
	return r.finished[0]
}

// newReportingService returns a CatalogService with no dependencies, enough
// for every push that ends before it reaches a repository, and the recorder it
// reports to.
func newReportingService() (*service.CatalogService, *recordingMetrics) {
	rec := &recordingMetrics{}
	svc := service.NewCatalogService(service.CatalogDeps{})
	svc.SetMetrics(rec)
	return svc, rec
}

// capturingLogger attaches a JSON logger to ctx and returns the buffer it
// writes to.
func capturingLogger(ctx context.Context) (context.Context, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return reqctx.IntoContext(ctx, logger), &buf
}

// pushLine returns the exchange.catalog_push line from buf.
func pushLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	for line := range bytes.SplitSeq(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, line)
		}
		if rec["msg"] == "exchange.catalog_push" {
			return rec
		}
	}
	t.Fatalf("no exchange.catalog_push line in:\n%s", buf.String())
	return nil
}

func validPush() *forav1.PushResourcesRequest {
	title := "a page"
	return &forav1.PushResourcesRequest{
		Ver:      helpers.ProtocolVersion,
		TenantId: "t1",
		CallerId: "pub.example",
		Entries:  []*forav1.ResourceEntry{{Domain: "pub.example", Path: "/a", Title: &title}},
	}
}

// A push refused for a reason the caller owns counts as rejected, with
// nothing stored, and still writes its INFO line.
func TestPushResources_ReportsARefusedPushAsRejected(t *testing.T) {
	svc, rec := newReportingService()
	ctx, logs := capturingLogger(context.Background())
	req := validPush()
	req.CallerId = ""

	if _, err := svc.PushResources(ctx, req, service.PushSourceOther); err == nil {
		t.Fatal("push without caller_id accepted")
	}
	got := rec.lastPush(t)
	if got != (finishedPush{result: service.PushResultRejected}) {
		t.Fatalf("PushFinished(%+v), want rejected with no entries", got)
	}
	if !slices.Equal(rec.phases, []service.PushPhase{service.PushPhaseTotal}) {
		t.Fatalf("phases = %v, want only total: the push ended before validation", rec.phases)
	}
	line := pushLine(t, logs)
	if line["level"] != "INFO" || line["result"] != "rejected" || line["entries"] != float64(1) {
		t.Fatalf("push line = %v, want INFO, result rejected, 1 entry", line)
	}
}

// A push that fails on the Exchange's side counts as error and logs at WARN.
// Here no seat was selected, which the service reports as internal.
func TestPushResources_ReportsAnExchangeFaultAsError(t *testing.T) {
	svc, rec := newReportingService()
	ctx, logs := capturingLogger(context.Background())

	if _, err := svc.PushResources(ctx, validPush(), service.PushSourceOther); err == nil {
		t.Fatal("push without a selected seat accepted")
	}
	if got := rec.lastPush(t); got.result != service.PushResultError {
		t.Fatalf("result = %q, want error", got.result)
	}
	want := []service.PushPhase{service.PushPhaseValidate, service.PushPhaseTotal}
	if !slices.Equal(rec.phases, want) {
		t.Fatalf("phases = %v, want %v", rec.phases, want)
	}
	if line := pushLine(t, logs); line["level"] != "WARN" || line["result"] != "error" || line["err"] == nil {
		t.Fatalf("push line = %v, want WARN, result error, with err", line)
	}
}

// A push whose caller went away counts as canceled whatever else it ran into:
// that caller saw no answer, which is what the result exists to count.
func TestPushResources_ReportsAGoneCallerAsCanceled(t *testing.T) {
	svc, rec := newReportingService()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx, logs := capturingLogger(ctx)

	if _, err := svc.PushResources(ctx, validPush(), service.PushSourceOther); err == nil {
		t.Fatal("push accepted")
	}
	if got := rec.lastPush(t); got.result != service.PushResultCanceled {
		t.Fatalf("result = %q, want canceled", got.result)
	}
	if line := pushLine(t, logs); line["level"] != "INFO" || line["result"] != "canceled" {
		t.Fatalf("push line = %v, want INFO, result canceled", line)
	}
}

// A service with no metrics wired, and one wired with nil, reports nothing
// and does not fail.
func TestPushResources_RunsWithoutMetrics(t *testing.T) {
	for _, set := range []bool{false, true} {
		svc := service.NewCatalogService(service.CatalogDeps{})
		if set {
			svc.SetMetrics(nil)
		}
		empty := &forav1.PushResourcesRequest{Ver: helpers.ProtocolVersion}
		_, err := svc.PushResources(context.Background(), empty, service.PushSourceOther)
		if err == nil {
			t.Fatal("empty push accepted")
		}
	}
}
