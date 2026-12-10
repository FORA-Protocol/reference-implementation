//go:build integration

package transport_test

import (
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
)

// The Agent→Exchange catalog round-trip, in one place: push a resource through
// PushResources, discover it through DiscoverResources, hand back the offer.
// Every suite that needs an offer to execute against starts here, so it arranges
// its state through the same public surface an agent uses and never reaches past
// a layer (Testing Doctrine §9).
//
// Each helper is the general form plus a thin wrapper that supplies the harness
// tenant. A suite that needs a different tenant or a bare URI calls the general
// form; it does not write a second round-trip.

// discoverURI discovers the offers for one absolute URI. Every discovery in the
// package goes through here.
//
// The query carries no Id: ResourceQuery.Id was removed in the WBA-split proto.
// That is the kind of change this single call site exists to absorb — a second
// copy of the request would still be building the old shape.
func discoverURI(t *testing.T, h *testHarness, uri string) []*forav1.Offer {
	t.Helper()
	resp, err := h.exchangeClient.DiscoverResources(h.ctx, connect.NewRequest(
		newResourceQuery(newRequester("agent-test", "agent.example"), []string{uri})))
	if err != nil {
		t.Fatalf("discover %s: %v", uri, err)
	}
	if len(resp.Msg.GetOffers()) == 0 {
		t.Fatalf("no offers returned for %s", uri)
	}
	return resp.Msg.GetOffers()
}

// discoverOffer discovers one URI and returns its first signed offer, which is
// what a caller executing against a specific resource wants.
func discoverOffer(t *testing.T, h *testHarness, uri string) *forav1.Offer {
	t.Helper()
	return discoverURI(t, h, uri)[0]
}

// discoverPath discovers the offers for a single path under the harness tenant.
func discoverPath(t *testing.T, h *testHarness, path string) []*forav1.Offer {
	t.Helper()
	return discoverURI(t, h, "https://"+h.siteDomain+path)
}

// discoverFirst discovers the offers for the default seeded path.
func discoverFirst(t *testing.T, h *testHarness) []*forav1.Offer {
	t.Helper()
	return discoverPath(t, h, "/articles/hello")
}

// pushDiscoverTermOfferForTenant pushes a single-entry catalog at domain+path
// carrying term, under an arbitrary tenant, and returns the first discovered
// offer.
//
// The tenant is a parameter because the reporting gate is keyed on
// (tenant, agent): proving that a denial for one tenant leaves another tenant's
// item alone needs an offer that resolves somewhere other than the harness
// tenant. That is one argument, not a second round-trip.
func pushDiscoverTermOfferForTenant(
	t *testing.T, h *testHarness, tenantID, domain, path string, term *forav1.LicenseTerm,
) *forav1.Offer {
	t.Helper()
	pushEntry(t, h, tenantID, &forav1.ResourceEntry{
		Domain: domain,
		Path:   path,
		Terms:  []*forav1.LicenseTerm{term},
	})
	return discoverURI(t, h, "https://"+domain+path)[0]
}

// pushEntry pushes one catalog entry under tenantID through the signed
// PushResources RPC and fails the test if the push is refused. It is the push
// leg of every push-then-discover round-trip above; a test that needs a
// resource-level field, such as the resource's estimate, passes the whole
// entry rather than writing a second push.
func pushEntry(t *testing.T, h *testHarness, tenantID string, entry *forav1.ResourceEntry) {
	t.Helper()
	if err := pushEntryRaw(h, tenantID, entry); err != nil {
		t.Fatalf("push %s%s: %v", entry.GetDomain(), entry.GetPath(), err)
	}
}

// pushEntryRaw is pushEntry returning the push's error instead of failing the
// test, for the tests that assert a push is refused.
func pushEntryRaw(h *testHarness, tenantID string, entry *forav1.ResourceEntry) error {
	_, err := h.catalogClient.PushResources(h.ctx, connect.NewRequest(
		newPushRequest(tenantID, "agent-test", []*forav1.ResourceEntry{entry})))
	return err
}

// pushDiscoverTermOffer pushes a single-entry catalog at path carrying term
// under the harness tenant, discovers it, and returns the first offer. The
// priced and free-resource suites both reuse it, so a PER_UNIT term and a FREE
// term exercise the identical public path.
func pushDiscoverTermOffer(t *testing.T, h *testHarness, path string, term *forav1.LicenseTerm) *forav1.Offer {
	t.Helper()
	return pushDiscoverTermOfferForTenant(t, h, h.tenantID, h.siteDomain, path, term)
}

// pushDiscoverOffer pushes a catalog entry under the harness tenant with the
// given EstimatedQuantity, discovers it, and returns the first offer. Pricing —
// including estimated_quantity, which the reporting obligation records — is
// term-derived.
func pushDiscoverOffer(t *testing.T, h *testHarness, estimatedQty int32) *forav1.Offer {
	t.Helper()
	return pushDiscoverTermOffer(t, h, "/articles/hello", seedPricedTermEst(estimatedQty))
}
