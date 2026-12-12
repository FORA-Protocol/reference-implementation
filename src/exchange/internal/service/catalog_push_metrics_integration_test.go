//go:build integration

package service_test

import (
	"context"
	"slices"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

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
