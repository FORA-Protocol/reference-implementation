//go:build integration

package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/proto"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

// TestPushResources_HostCheckStopsACrossSiteResourceIDSquat proves the host
// check stops one site's contributor from taking another site's resource id.
//
// A catalog row's resource id is scoped by the entry's domain, while the site
// and contributor gates check the host of the URI that the domain and the path
// join into. An entry whose path moves that host splits the two. A contributor
// of attacker.example pushes, for victim.example, the path
// "@attacker.example/pwned.txt" with the content id "story-1". The joined URI's
// host is attacker.example, so every gate checks attacker.example and passes,
// while the row would take the resource id victim.example's own page story-1
// maps to. victim.example's own push of story-1 would then be refused, because
// that id would already hold another URI.
//
// The wire rule on ResourceEntry.path refuses this push before the service
// runs, so the RPC cannot reach what this test checks: that the service's own
// host check refuses it too. The test therefore drives
// CatalogService.PushResources directly. Both legs stay on the service's own
// surfaces: the write goes service → repository → database, and the read is
// the service's catalog snapshot, rebuilt from the committed rows by Bootstrap.
// That is a persistence round-trip at the service tier, not a protocol
// round-trip.
func TestPushResources_HostCheckStopsACrossSiteResourceIDSquat(t *testing.T) {
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)
	const victim, attacker = "victim.example", "attacker.example"
	svc, ctx := newPushService(t, ctx, pool, repo.NewCatalogRepo(sqlc.New(pool)), victim, attacker)
	logs, logger := testutil.NewLogCapture()
	ctx = reqctx.IntoContext(ctx, logger)

	squat := &forav1.ResourceEntry{Domain: victim, Path: "@" + attacker + "/pwned.txt", ContentId: proto.String("story-1")}
	squatURI := "https://" + victim + "@" + attacker + "/pwned.txt"
	_, err := svc.PushResources(ctx, pushRequest(attacker, squat), service.PushSourceOther)
	assertInvalidEntry(t, err)

	// A refusal does not rebuild the snapshot, so rebuild it from the committed
	// rows before reading it: nothing of the squat may have been stored.
	if err := svc.Bootstrap(ctx); err != nil {
		t.Fatalf("rebuild the snapshot: %v", err)
	}
	for _, uri := range []string{squatURI, "https://" + attacker + "/pwned.txt"} {
		if _, verdict := svc.Snapshot().Lookup("t1", uri); verdict != service.LookupMiss {
			t.Errorf("%s is in the catalog after the squat was refused", uri)
		}
	}

	own := &forav1.ResourceEntry{Domain: victim, Path: "/story-1", ContentId: proto.String("story-1")}
	if _, err := svc.PushResources(ctx, pushRequest(victim, own), service.PushSourceOther); err != nil {
		t.Fatalf("%s's own push of story-1 was refused: %v", victim, err)
	}
	if _, verdict := svc.Snapshot().Lookup("t1", "https://"+victim+"/story-1"); verdict != service.LookupHitPublic {
		t.Fatalf("%s's own story-1 is not in the catalog after its push was accepted", victim)
	}

	rec := logs.AssertLoggedOnce(t, "exchange.catalog_push.reject", "WARN")
	if rec["reason"] != service.RejectionReasonInvalidEntry || rec["uri"] != squatURI {
		t.Errorf("reject line has reason %v and uri %v; want %s and %s",
			rec["reason"], rec["uri"], service.RejectionReasonInvalidEntry, squatURI)
	}
}

// assertInvalidEntry checks that a push was refused as a caller error naming
// invalid_entry. It reports with Errorf rather than stopping the test, so a run
// without the host check goes on to show what the squat costs the victim site.
func assertInvalidEntry(t *testing.T, err error) {
	t.Helper()
	var exErr *exchange.Error
	if !errors.As(err, &exErr) || exErr.Kind != exchange.KindInvalidRequest {
		t.Errorf("squat push: err = %v, want an invalid-request refusal", err)
		return
	}
	if !strings.Contains(exErr.Error(), service.RejectionReasonInvalidEntry) {
		t.Errorf("squat refusal %q does not name %s", exErr.Error(), service.RejectionReasonInvalidEntry)
	}
}
