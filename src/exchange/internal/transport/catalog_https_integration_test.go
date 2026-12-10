//go:build integration

package transport_test

import (
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
)

// TestDiscover_CatalogSellsAtHTTPSOnly: a pushed page is stored and sold at its
// https address. Discovery of that address finds the page; discovery of the same
// host and path over http finds nothing, because no page is ever sold at a
// plaintext address.
func TestDiscover_CatalogSellsAtHTTPSOnly(t *testing.T) {
	h := newTestHarness(t)
	seedCatalog(t, h)
	requester := newRequester("agent-test", "agent.example")

	secure := "https://" + h.siteDomain + "/articles/hello"
	resp, err := h.exchangeClient.DiscoverResources(h.ctx,
		connect.NewRequest(newResourceQuery(requester, []string{secure})))
	if err != nil {
		t.Fatalf("discover %s: %v", secure, err)
	}
	if n := len(resp.Msg.GetOffers()); n != 1 {
		t.Fatalf("discover %s: %d offers, want 1", secure, n)
	}

	plaintext := "http://" + h.siteDomain + "/articles/hello"
	resp, err = h.exchangeClient.DiscoverResources(h.ctx,
		connect.NewRequest(newResourceQuery(requester, []string{plaintext})))
	if err != nil {
		t.Fatalf("discover %s: %v", plaintext, err)
	}
	groups := resp.Msg.GetOfferGroups()
	if len(groups) != 1 {
		t.Fatalf("discover %s answered %d offer groups, want 1", plaintext, len(groups))
	}
	group := groups[0]
	if len(group.GetOffers()) != 0 ||
		group.GetAbsenceReason() != forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_NOT_IN_CATALOG {
		t.Fatalf("discover %s answered %v, want not in catalog", plaintext, group)
	}
}
