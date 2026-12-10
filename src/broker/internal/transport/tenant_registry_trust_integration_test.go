//go:build integration

package transport_test

// Trust flips in the hosted-tenant registry file, driven through
// BrokerService.Resolve and BrokerService.ExecuteTransaction.
//
// A hosted tenant is suspended by flipping its entry to BLOCKED and reactivated
// by flipping it back to VERIFIED under the same id. Each test arranges only by
// writing the file and running one refresher pass, and reads the outcome back
// through the public RPCs. The Exchange itself is not changed by any of this:
// these tests claim nothing about what an Exchange answers while the Broker
// still holds a stale entry.

import (
	"net/http"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/repo"
)

// newResolveTenantFile is a tenant file for the resolve fixture, read by the
// refresher the fixture's own probes go through. The fixture must leave the
// Exchange unregistered, so the file is the only thing that names it.
func newResolveTenantFile(t *testing.T, fx *fixture) *tenantFile {
	t.Helper()
	logs, logger := testutil.NewLogCapture()
	return attachTenantFile(t, newRefresher(fx), repo.NewExchangeRepo(fx.pool), logs, logger)
}

// acmeTenant is the fixture Exchange's entry under one tenant id at trust.
func acmeTenant(fx *fixture, trust string) string {
	return tenantDoc(tenantEntry("tenant-acme", mockExchangeDomain, fx.endpoints.byDomain[mockExchangeDomain], trust))
}

func newUnregisteredRoutingFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixture(t, t.Context(), fixtureOpts{
		providerDomain: "acme.example", captureLogs: true, upstream: startUnavailableExchange(t), unregistered: true,
	})
}

// TestTenantRegistryFile_ABlockedTenantIsNoLongerResolvedAfterOnePass suspends
// a routed tenant through the file. One pass later a resolve is refused as not
// in the catalog, the Exchange is not dialled, and the pass did not probe it.
func TestTenantRegistryFile_ABlockedTenantIsNoLongerResolvedAfterOnePass(t *testing.T) {
	fx := newUnregisteredRoutingFixture(t)
	file := newResolveTenantFile(t, fx)
	file.write(t, acmeTenant(fx, repo.TrustLevelVerified))
	file.pass(t)
	assertRoutedToExchange(t, fx, "while the tenant is VERIFIED")

	file.write(t, acmeTenant(fx, repo.TrustLevelBlocked))
	probes := fx.wire.healthzProbeCount()
	file.pass(t)

	assertNotRoutedToExchange(t, fx,
		forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_NOT_IN_CATALOG, "after the pass that blocked it")
	if got := fx.wire.healthzProbeCount(); got != probes {
		t.Errorf("the pass that blocked the tenant probed it %d times, want 0", got-probes)
	}
}

// TestTenantRegistryFile_ABlockedTenantIsRefusedAPurchaseAfterOnePass is the
// same suspension through ExecuteTransaction: an item from the tenant is
// refused and nothing is sent to it.
func TestTenantRegistryFile_ABlockedTenantIsRefusedAPurchaseAfterOnePass(t *testing.T) {
	env := newPurchaseTestEnv(t)
	file := newTenantFile(t, env.exchangeRepo, env.endpoints)
	tenant := startUnavailableExchange(t)
	file.write(t, tenantDoc(verifiedTenant("tenant-a", tenant)))
	file.pass(t)
	assertPurchaseRouted(t, env, tenant, "tx-verified", "while the tenant is VERIFIED")

	file.write(t, tenantDoc(tenantEntry("tenant-a", tenant.domain, tenant.url, repo.TrustLevelBlocked)))
	file.pass(t)

	assertPurchaseUnregistered(t, env, tenant, "tx-blocked")
}

// TestTenantRegistryFile_AReactivatedTenantIsRoutedOnceItsProbeIsLive flips a
// blocked tenant back to VERIFIED under the same id. The next pass probes it
// again; while the probe finds it down the tenant is not routed to, and once a
// pass finds it live, Resolve routes to it with no further file change.
func TestTenantRegistryFile_AReactivatedTenantIsRoutedOnceItsProbeIsLive(t *testing.T) {
	ctx := t.Context()
	fx := newUnregisteredRoutingFixture(t)
	file := newResolveTenantFile(t, fx)
	file.write(t, acmeTenant(fx, repo.TrustLevelBlocked))
	file.pass(t)
	assertNotRoutedToExchange(t, fx,
		forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_NOT_IN_CATALOG, "while the tenant is BLOCKED")

	fx.wire.setHealthz(http.StatusServiceUnavailable)
	file.write(t, acmeTenant(fx, repo.TrustLevelVerified))
	probes := fx.wire.healthzProbeCount()
	file.pass(t)
	if fx.wire.healthzProbeCount() == probes {
		t.Fatal("the pass that reactivated the tenant did not probe it")
	}
	assertTransitionLogged(t, fx.logs, mockExchangeDomain, repo.ProbeDown, "WARN")
	assertNotRoutedToExchange(t, fx,
		forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_TEMPORARILY_UNAVAILABLE, "while its probe is down")

	fx.wire.setHealthz(http.StatusOK)
	refreshOnce(t, file.refresher, ctx)
	assertRoutedToExchange(t, fx, "after a pass found it live")
}
