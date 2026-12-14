//go:build integration

package service_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

type overlappingPushMetrics struct {
	recordingMetrics
	onFirstPhase func()
}

func (m *overlappingPushMetrics) ObservePushPhase(phase service.PushPhase, d time.Duration) {
	m.recordingMetrics.ObservePushPhase(phase, d)
	if run := m.onFirstPhase; run != nil {
		m.onFirstPhase = nil
		run()
	}
}

// The second push finishes while the first push reports its phase timings.
// Only the service metrics interface lets the test force this order.
func TestPushResources_ReportsSnapshotsInPublicationOrder(t *testing.T) {
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)
	svc, ctx := newPushService(t, ctx, pool, repo.NewCatalogRepo(sqlc.New(pool)), pushTestSiteDomain)
	bootstrapped(t, ctx, svc)
	rec := &overlappingPushMetrics{onFirstPhase: func() {
		if err := push(ctx, svc, page("/b", "second")); err != nil {
			t.Fatalf("second push: %v", err)
		}
	}}
	svc.SetMetrics(rec)
	if err := push(ctx, svc, page("/a", "first")); err != nil {
		t.Fatalf("first push: %v", err)
	}
	want := []observedSnapshot{
		{trigger: service.SnapshotTriggerPush, rows: 1},
		{trigger: service.SnapshotTriggerPush, rows: 2},
	}
	if !slices.Equal(rec.snapshots, want) {
		t.Fatalf("snapshot reports = %+v, want %+v", rec.snapshots, want)
	}
}

// TestPushResources_ReportsBootstrapAndAnAcceptedPush checks what a real
// bootstrap and a real push against Postgres report: the bootstrap's snapshot,
// then every phase of an accepted push, the entries it stored and the snapshot
// it published; then a push refused at the gates, which stores nothing and
// counts its entries as rejected.
func TestPushResources_ReportsBootstrapAndAnAcceptedPush(t *testing.T) {
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)
	svc, ctx := newPushService(t, ctx, pool, repo.NewCatalogRepo(sqlc.New(pool)), pushTestSiteDomain)
	rec := &recordingMetrics{}
	svc.SetMetrics(rec)
	bootstrapped(t, ctx, svc)
	if want := []observedSnapshot{{trigger: service.SnapshotTriggerBootstrap}}; !slices.Equal(rec.snapshots, want) {
		t.Fatalf("bootstrap reported %+v, want %+v", rec.snapshots, want)
	}

	if err := push(ctx, svc, page("/a", "first"), page("/b", "first")); err != nil {
		t.Fatalf("push: %v", err)
	}
	if got := rec.lastPush(t); got != (finishedPush{result: service.PushResultAccepted, accepted: 2}) {
		t.Fatalf("PushFinished(%+v), want accepted with 2 entries", got)
	}
	wantPhases := []service.PushPhase{
		service.PushPhaseValidate, service.PushPhaseWait, service.PushPhasePersist,
		service.PushPhaseRebuild, service.PushPhaseTotal,
	}
	if !slices.Equal(rec.phases, wantPhases) {
		t.Fatalf("phases = %v, want %v", rec.phases, wantPhases)
	}
	want := observedSnapshot{trigger: service.SnapshotTriggerPush, rows: 2}
	if got := rec.snapshots[len(rec.snapshots)-1]; got != want {
		t.Fatalf("push reported snapshot %+v, want push with 2 rows", got)
	}

	rec.finished = nil
	unregistered := page("/c", "elsewhere")
	unregistered.Domain = "unregistered.example"
	if err := push(ctx, svc, page("/d", "here"), unregistered); err == nil {
		t.Fatal("push naming an unregistered site accepted")
	}
	if got := rec.lastPush(t); got != (finishedPush{result: service.PushResultRejected, rejected: 1}) {
		t.Fatalf("PushFinished(%+v), want rejected with 1 entry refused and none stored", got)
	}
}
