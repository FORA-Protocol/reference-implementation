//go:build integration

package service_test

import (
	"context"
	"strings"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

// TestPushResources_RefusesNULInADomainOrPathBelowTheWire proves that the
// catalog's own check refuses U+0000 in an entry's domain and path and names
// the field, so the refusal does not depend on the protocol's wire rules.
//
// The wire patterns on ResourceEntry.domain and ResourceEntry.path refuse a
// control character before the service runs, so the RPC cannot reach this
// case. The test therefore drives CatalogService.PushResources directly, as a
// protocol version without those patterns would let such an entry arrive.
// Without the check, the URL parser would still refuse the joined URI, but the
// refusal would name no field: the detail is what shows the check ran.
//
// Each case pushes the bad entry beside a valid sibling. Both legs stay on the
// service's own surfaces: the write goes service → repository → database, and
// the read is the service's catalog snapshot, rebuilt from the committed rows
// by Bootstrap. That is a persistence round-trip at the service tier, not a
// protocol round-trip.
func TestPushResources_RefusesNULInADomainOrPathBelowTheWire(t *testing.T) {
	for _, tc := range []struct {
		field string
		entry *forav1.ResourceEntry
	}{
		{"domain", &forav1.ResourceEntry{Domain: pushTestSiteDomain + "\x00", Path: "/nul-domain"}},
		{"path", &forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: "/nul\x00path"}},
	} {
		t.Run(tc.field, func(t *testing.T) { assertNULRefusedBelowTheWire(t, tc.field, tc.entry) })
	}
}

// assertNULRefusedBelowTheWire pushes entry, which holds U+0000 in field, beside
// a valid sibling, and checks the whole refusal: invalid_entry with the detail
// that names the field, nothing stored, the sibling stored when pushed alone,
// and one reject line carrying the same detail.
func assertNULRefusedBelowTheWire(t *testing.T, field string, entry *forav1.ResourceEntry) {
	t.Helper()
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)
	svc, ctx := newPushService(t, ctx, pool, repo.NewCatalogRepo(sqlc.New(pool)), pushTestSiteDomain)
	logs, logger := testutil.NewLogCapture()
	ctx = reqctx.IntoContext(ctx, logger)
	sibling := &forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: "/sibling"}
	siblingURI := "https://" + pushTestSiteDomain + "/sibling"

	err := push(ctx, svc, sibling, entry)
	assertInvalidEntry(t, err)
	detail := field + " contains the NUL character U+0000, which the catalog cannot store"
	if err == nil || !strings.Contains(err.Error(), "("+service.RejectionReasonInvalidEntry+": "+detail+")") {
		t.Errorf("refusal %v does not name the field; want detail %q", err, detail)
	}
	// A refusal stores nothing: the sibling is not among the committed rows.
	bootstrapped(t, ctx, svc)
	if _, verdict := svc.Snapshot().Lookup("t1", siblingURI); verdict != service.LookupMiss {
		t.Errorf("%s is in the catalog after its push was refused", siblingURI)
	}
	// The control: the same sibling pushed alone is stored.
	if err := push(ctx, svc, sibling); err != nil {
		t.Fatalf("the sibling pushed alone was refused: %v", err)
	}
	bootstrapped(t, ctx, svc)
	if _, verdict := svc.Snapshot().Lookup("t1", siblingURI); verdict != service.LookupHitPublic {
		t.Errorf("%s is not in the catalog after its push alone was accepted", siblingURI)
	}

	rec := logs.AssertLoggedOnce(t, "exchange.catalog_push.reject", "WARN")
	if rec["reason"] != service.RejectionReasonInvalidEntry || rec["detail"] != detail {
		t.Errorf("reject line has reason %v and detail %v; want %s and %q",
			rec["reason"], rec["detail"], service.RejectionReasonInvalidEntry, detail)
	}
}
