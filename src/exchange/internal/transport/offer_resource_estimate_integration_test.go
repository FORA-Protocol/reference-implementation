//go:build integration

package transport_test

// The estimate a publisher states once for a resource, on
// ResourceEntry.estimated_quantity, driven through the public RPCs: pushed with
// the entry, carried onto the signed metered offer at discovery, and charged at
// execute. The pinned protocol's Offer.pricing rule: "When the publisher states
// one — on the term's own pricing, or once for the resource on
// ResourceEntry.estimated_quantity — the Exchange carries it here as
// estimated_quantity, the term's own estimate taking precedence."
//
// Every leg goes through an RPC: PushResources, DiscoverResources,
// ExecuteTransaction, and GetAccountStatus for the buyer's balance.

import (
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/proto"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// estimatedPath is the one page these tests push. Each test runs on its own
// reset database, so no test sees another's entry.
const estimatedPath = "/articles/estimated"

// pushEstimated pushes estimatedPath on the harness site carrying terms and the
// resource-level estimate (nil states none), and returns the discovered offers.
func pushEstimated(t *testing.T, h *testHarness, estimate *int32, terms ...*forav1.LicenseTerm) []*forav1.Offer {
	t.Helper()
	pushEntry(t, h, h.tenantID, &forav1.ResourceEntry{
		Domain: h.siteDomain, Path: estimatedPath, EstimatedQuantity: estimate, Terms: terms,
	})
	return discoverURI(t, h, "https://"+h.siteDomain+estimatedPath)
}

// TestDiscover_ResourceEstimateOnTheOffer pushes one term with a resource-level
// estimate and checks the estimate the signed offer carries and what buying it
// costs: the item's cost, and the drop in the buyer's balance read back through
// GetAccountStatus. A successful purchase also proves the signature covers the
// carried estimate, because execute verifies the offer it is presented.
func TestDiscover_ResourceEstimateOnTheOffer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		term     *forav1.LicenseTerm
		resource *int32
		want     int32 // the offer's estimate; 0 means it states none
		cost     string
	}{
		{
			name: "metered term without its own: the resource's is carried and charged",
			term: exchangetest.PerUnitTerm("0.05", 0), resource: proto.Int32(7), want: 7, cost: "0.35",
		},
		{
			name: "metered term with its own: the term's wins",
			term: exchangetest.PerUnitTerm("0.05", 3), resource: proto.Int32(7), want: 3, cost: "0.15",
		},
		{
			name: "a resource estimate of zero states none: one unit is charged",
			term: exchangetest.PerUnitTerm("0.05", 0), resource: proto.Int32(0), want: 0, cost: "0.05",
		},
		{
			name: "a flat term never carries the resource's: the rate is the charge",
			term: flatTerm("flat", "0.40"), resource: proto.Int32(7), want: 0, cost: "0.40",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHarness(t)
			offers := pushEstimated(t, h, tc.resource, tc.term)
			if len(offers) != 1 {
				t.Fatalf("got %d offers, want the one the term makes", len(offers))
			}
			assertOfferEstimate(t, offers[0], tc.want)

			before := statusBalances(t, h.ctx, h.exchangeClient)[harnessCurrency]
			item := executeOffer(t, h, "tx-estimated", offers[0])
			after := statusBalances(t, h.ctx, h.exchangeClient)[harnessCurrency]
			if got := item.GetCost().GetAmount(); !sameMoney(got, tc.cost) {
				t.Errorf("item cost = %q, want %s", got, tc.cost)
			}
			if drop := moneyDrop(t, before, after); !sameMoney(drop, tc.cost) {
				t.Errorf("balance dropped by %s, want %s", drop, tc.cost)
			}
		})
	}
}

// TestDiscover_OnlyTheMeteredOfferCarriesTheResourceEstimate pushes a resource
// with a FREE term and a metered term and an estimate of 7. Each term yields its
// own offer; only the metered one carries the estimate.
func TestDiscover_OnlyTheMeteredOfferCarriesTheResourceEstimate(t *testing.T) {
	h := newTestHarness(t)
	offers := pushEstimated(t, h, proto.Int32(7), exchangetest.FreeTerm(), exchangetest.PerUnitTerm("0.05", 0))
	if len(offers) != 2 {
		t.Fatalf("got %d offers, want one per term", len(offers))
	}
	for _, o := range offers {
		switch o.GetPricing().GetModel() {
		case forav1.PricingModel_PRICING_MODEL_PER_UNIT:
			assertOfferEstimate(t, o, 7)
		case forav1.PricingModel_PRICING_MODEL_FREE:
			assertOfferEstimate(t, o, 0)
		default:
			t.Errorf("unexpected offer model %v", o.GetPricing().GetModel())
		}
	}
}

// TestPushResources_NegativeResourceEstimateRefused is the negative path: a
// resource estimate below zero breaks the ResourceEntry wire rule (int32.gte =
// 0), so the push is refused invalid_argument and nothing is stored — the page
// stays out of the catalog.
func TestPushResources_NegativeResourceEstimateRefused(t *testing.T) {
	h := newTestHarness(t)
	err := pushEntryRaw(h, h.tenantID, &forav1.ResourceEntry{
		Domain: h.siteDomain, Path: estimatedPath, EstimatedQuantity: proto.Int32(-1),
		Terms: []*forav1.LicenseTerm{exchangetest.PerUnitTerm("0.05", 0)},
	})
	assertConnectCode(t, err, connect.CodeInvalidArgument)
	assertNotInCatalog(t, h, h.exchangeClient, harnessExchangeDomain, "https://"+h.siteDomain+estimatedPath)
}

// assertOfferEstimate checks the estimate offer states: want, or none when want
// is 0. An offer never states an estimate of zero (the
// offer.metered.estimate_positive rule), so 0 can only mean "none".
func assertOfferEstimate(t *testing.T, offer *forav1.Offer, want int32) {
	t.Helper()
	got := offer.GetPricing().EstimatedQuantity
	switch {
	case want == 0 && got != nil:
		t.Errorf("the %v offer states an estimate of %d, want none", offer.GetPricing().GetModel(), *got)
	case want != 0 && (got == nil || *got != want):
		t.Errorf("the %v offer states estimate %v, want %d", offer.GetPricing().GetModel(), got, want)
	}
}
