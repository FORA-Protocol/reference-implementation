//go:build integration

package transport_test

import (
	"crypto/ed25519"
	"strings"
	"testing"

	connect "connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// Each test below runs one Exchange that serves two seats, selected by Host:
// the harness seat (A) and seat B. Seat A first accepts a push of a page, then
// a push of the same page is refused on seat B. The refusal is checked three
// ways: the caller's error, the operator's audit line, and a DiscoverResources
// read on both seats showing that seat A still answers with its own term and
// seat B has no entry. Every leg goes through the public RPCs.

// refusedOnTenantB is the path every test here pushes.
const refusedOnTenantB = "/articles/refused-on-tenant-b"

// acceptOnA pushes refusedOnTenantB of domain on seat A, which must accept it,
// and returns the page's URI.
func (p *servedTenantPair) acceptOnA(t *testing.T, domain string) string {
	t.Helper()
	if err := p.pushSite(p.viewA(), domain, "page", refusedOnTenantB); err != nil {
		t.Fatalf("push on seat A: %v", err)
	}
	return "https://" + domain + refusedOnTenantB
}

// assertOnlyOnA checks that seat A answers uri with its own term and seat B
// answers it as not in its catalog.
func (p *servedTenantPair) assertOnlyOnA(t *testing.T, uri string) {
	t.Helper()
	p.discoverOwnTerm(t, p.viewA(), uri)
	assertNotInCatalog(t, p.h, clientAt(p.h, tenantBDomain()), tenantBDomain(), uri)
}

// assertRefusedOnB checks the caller's InvalidArgument naming reason, the audit
// line under the same reason, and that only seat A holds uri.
func (p *servedTenantPair) assertRefusedOnB(t *testing.T, err error, uri, reason string) {
	t.Helper()
	assertConnectError(t, err, connect.CodeInvalidArgument, reason)
	assertCatalogRejectLoggedForURI(t, p.logs, uri, reason)
	p.assertOnlyOnA(t, uri)
}

// TestPushResources_TwoTenants_ForeignTenantIdRefused sends a push to seat B
// whose payload names seat A's tenant_id, at a rate neither seat uses. The seat
// comes from the Host, so the push is refused as a tenant mismatch. Seat A's
// row keeps its own rate, and seat B stores nothing.
func TestPushResources_TwoTenants_ForeignTenantIdRefused(t *testing.T) {
	p := newServedTenantPair(t)
	uri := p.acceptOnA(t, p.h.siteDomain)

	forged := tenantView{host: tenantBDomain(), id: p.h.tenantID, rate: "0.09"}
	err := p.push(forged, "page", refusedOnTenantB)
	p.assertRefusedOnB(t, err, uri, service.RejectionReasonTenantMismatch)
}

// TestPushResources_TwoTenants_UnlistedContributorRefused has a caller that the
// site's manifest does not list as a contributor push, on seat B, a page of a
// site both seats list. Seat A holds the page from the listed contributor. The
// push is refused, and neither seat's catalog changes.
func TestPushResources_TwoTenants_UnlistedContributorRefused(t *testing.T) {
	p := newServedTenantPair(t)
	uri := p.acceptOnA(t, p.h.siteDomain)

	const stranger = "agent-stranger"
	_, priv := p.h.addCallerWithKey(t, stranger, "AGENT")
	p.h.registry.Put(stranger, priv.Public().(ed25519.PublicKey))
	b := p.viewB()
	_, err := catalogClientAs(p.h, b.host, stranger, priv).PushResources(p.h.ctx, connect.NewRequest(
		exchangetest.PushRequest(b.host, b.id, stranger, pricedEntry(b.rate, p.h.siteDomain, "page", refusedOnTenantB))))
	p.assertRefusedOnB(t, err, uri, service.RejectionReasonNotInContributors)
}

// TestPushResources_TwoTenants_AttestedOwnerMismatchRefused serves a manifest
// whose entry for seat B attests a payee other than the one the site is
// registered under, while its entry for seat A attests the registered payee.
// Seat A accepts the page and seat B refuses the same push.
func TestPushResources_TwoTenants_AttestedOwnerMismatchRefused(t *testing.T) {
	const otherPayee = "owner-someone-else"
	p := newServedTenantPairWith(t, harnessOptions{manifests: bothTenantsManifests{payeeB: otherPayee}})
	repotest.SeedPublisher(t, p.h.ctx, p.h.pool, otherPayee, "Harmonia Records")
	uri := p.acceptOnA(t, p.h.siteDomain)

	err := p.push(p.viewB(), "page", refusedOnTenantB)
	p.assertRefusedOnB(t, err, uri, service.RejectionReasonResourceOwnerMismatch)
}

// TestPushResources_TwoTenants_ListingActiveOnOtherTenantRefused pushes a page
// of a site that is listed ACTIVE on seat A and not listed on seat B. A listing
// on one seat does not let another seat sell the site, so seat B refuses the
// push and seat A's row is unchanged.
func TestPushResources_TwoTenants_ListingActiveOnOtherTenantRefused(t *testing.T) {
	p := newServedTenantPair(t)
	const domain = "listed-on-a-only.example"
	repotest.SeedSite(t, p.h.ctx, p.h.pool, repotest.Site{
		SeatTenantID: p.h.tenantID, Domain: domain, PublisherID: harnessResourceOwner,
	})
	uri := p.acceptOnA(t, domain)

	err := p.pushSite(p.viewB(), domain, "page", refusedOnTenantB)
	p.assertRefusedOnB(t, err, uri, service.RejectionReasonListingNotActive)
}

// TestPushResources_TwoTenants_InactiveTenantRefusesWhileOtherAccepts sets seat
// B to pending, then to suspended. Each time seat B refuses the push with its
// own error kind before reading any entry, and seat A accepts the same push.
// After seat B is active again, its catalog has no entry for the page.
//
// This refusal writes no exchange.catalog_push.reject line, and the test checks
// that: the seat is refused as a whole before any entry is classified, and that
// line is written per refused entry.
func TestPushResources_TwoTenants_InactiveTenantRefusesWhileOtherAccepts(t *testing.T) {
	for _, tc := range []struct {
		status repo.TenantStatus
		kind   string
	}{
		{repo.TenantStatusPending, kindTenantNotActive},
		{repo.TenantStatusSuspended, kindTenantSuspended},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			p := newServedTenantPair(t)
			setTenantStatusOf(t, p.h.pool, p.tenantB, tc.status)
			err := p.push(p.viewB(), "page", refusedOnTenantB)
			assertTenantRefusal(t, p.h, err, tc.kind)
			if strings.Contains(p.logs.String(), `"msg":"exchange.catalog_push.reject"`) {
				t.Errorf("the refusal of the whole seat wrote a catalog reject line:\n%s", p.logs.String())
			}
			uri := p.acceptOnA(t, p.h.siteDomain)

			setTenantStatusOf(t, p.h.pool, p.tenantB, repo.TenantStatusActive)
			p.assertOnlyOnA(t, uri)
		})
	}
}
