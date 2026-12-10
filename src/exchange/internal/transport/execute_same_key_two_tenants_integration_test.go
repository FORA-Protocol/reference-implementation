//go:build integration

package transport_test

import (
	"net/http"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
)

// One agent uses one request idempotency key on two tenants of one Exchange.
// Request claims are keyed by tenant, agent and key, so the key is free on
// each tenant: each tenant has its own purchase, its own answer and its own
// charge. Every purchase goes in through ExecuteTransaction on a tenant's
// hostname and every balance comes back through GetAccountStatus on a
// tenant's hostname, charged on one real TigerBeetle cluster. The only arrange
// below the RPCs is the funding, through tbtest under the tenant's namespace:
// the operator's manual credit is the only way to seed a ledger balance.
//
// No test reads the claims table. That a tenant holds no claim for a key is
// shown by a later purchase on that tenant with the same key and other items:
// a claim would refuse it as already_exists.

// fundedPair is a tbSeatPair billing in one currency, with the agent funded
// with 10.00 on both tenants and one page pushed to each.
func fundedPair(t *testing.T, path string) (s *tbSeatPair, offerA, offerB *forav1.Offer) {
	t.Helper()
	s = newTBSeatPair(t, e2eTBCurrency)
	s.fund(t, s.h.tenantID, s.h.billingRef, "10.00")
	s.fund(t, s.tenantB, s.refB, "10.00")
	return s, s.pushedOffer(t, s.viewA(), path), s.pushedOffer(t, s.viewB(), path)
}

// oneBalance is the balance map of a pair that bills in e2eTBCurrency only.
func oneBalance(amount string) map[string]string {
	return map[string]string{e2eTBCurrency: amount}
}

// delivered fails the test unless item was delivered.
func delivered(t *testing.T, what string, item *forav1.TransactionResultItem) {
	t.Helper()
	if item.GetRetrievalEndpoint() == "" {
		t.Fatalf("%s denied: %v", what, item.GetDenialReason())
	}
}

// sameResult fails the test unless got carries want's transaction and billing
// id.
func sameResult(t *testing.T, what string, got, want *forav1.TransactionResultItem) {
	t.Helper()
	if got.GetTransactionId() != want.GetTransactionId() || got.GetBillingId() != want.GetBillingId() {
		t.Fatalf("%s = (%q, %q), want (%q, %q)", what,
			got.GetTransactionId(), got.GetBillingId(), want.GetTransactionId(), want.GetBillingId())
	}
}

// TestTwoTenants_SameKeyIsASeparatePurchaseOnEachTenant buys tenant A's offer
// on tenant A at 0.05, then tenant B's offer on tenant B at 0.07 under the same
// idempotency key. Both requests carry the request-level proof. Tenant B's
// purchase is its own, with its own transaction and billing id, so its own
// hold, and it is charged to tenant B only. A retry on each tenant returns that
// tenant's stored answer, and neither tenant is charged twice.
//
// Every call, on both tenants, goes through ONE http.Client over the pair's
// one base transport. The tenant is chosen by the hostname of each request
// alone, so a client that reuses one connection pool for both hostnames still
// gets each tenant's own purchase answers and its own GetAccountStatus.
//
// Legs: ExecuteTransaction on each tenant's hostname, twice; GetAccountStatus
// on each tenant's hostname after the purchases and after the retries.
func TestTwoTenants_SameKeyIsASeparatePurchaseOnEachTenant(t *testing.T) {
	s, offerA, offerB := fundedPair(t, "/articles/same-key")
	h, a, b := s.h, s.viewA(), s.viewB()
	shared := &http.Client{Transport: newSigningTransport(h.baseTransport, h.callerID, h.callerPriv)}
	onA, onB := callerOver(h, shared, a.host), callerOver(h, shared, b.host)

	const key = "tx-same-key-on-both-tenants"
	reqA := claimedItemRequest(t, onA, key, offerA)
	reqB := claimedItemRequest(t, onB, key, offerB)
	firstA := buyWith(t, h.ctx, onA.client, a.host, reqA)
	firstB := buyWith(t, h.ctx, onB.client, b.host, reqB)
	delivered(t, "purchase on tenant A", firstA)
	delivered(t, "purchase on tenant B with tenant A's key", firstB)
	if firstB.GetTransactionId() == firstA.GetTransactionId() || firstB.GetBillingId() == firstA.GetBillingId() {
		t.Fatalf("tenant B answered tenant A's purchase (%q, %q), want its own",
			firstB.GetTransactionId(), firstB.GetBillingId())
	}
	wantBalances(t, h.ctx, onA.client, a.host, oneBalance("9.95"))
	wantBalances(t, h.ctx, onB.client, b.host, oneBalance("9.93"))

	sameResult(t, "retry on tenant A", buyWith(t, h.ctx, onA.client, a.host, reqA), firstA)
	sameResult(t, "retry on tenant B", buyWith(t, h.ctx, onB.client, b.host, reqB), firstB)
	wantBalances(t, h.ctx, onA.client, a.host, oneBalance("9.95"))
	wantBalances(t, h.ctx, onB.client, b.host, oneBalance("9.93"))
}

// raceBuys sends every request at once, each through its own caller, and
// returns the one result item of each in order.
func raceBuys(
	t *testing.T,
	s *tbSeatPair,
	reqs []*forav1.TransactionRequest,
	callers []executeCaller,
) []*forav1.TransactionResultItem {
	t.Helper()
	resps := make([]*connect.Response[forav1.TransactionResponse], len(reqs))
	fns := make([]func() error, len(reqs))
	for i := range reqs {
		fns[i] = func() error {
			resp, err := callers[i].client.ExecuteTransaction(s.h.ctx, connect.NewRequest(reqs[i]))
			resps[i] = resp
			return err
		}
	}
	items := make([]*forav1.TransactionResultItem, len(reqs))
	for i, err := range raceAll(fns...) {
		if err != nil {
			t.Fatalf("concurrent purchase %d: %v", i, err)
		}
		items[i] = singleResultItem(t, resps[i])
		delivered(t, "concurrent purchase", items[i])
	}
	return items
}

// TestTwoTenants_ConcurrentSameKeyMakesOneTransactionPerTenant first races two
// identical requests on tenant A: both answer the same transaction and
// billing id, and tenant A is charged once. It then races one request on
// tenant A and one on tenant B under one new key: each tenant answers its own
// transaction and is charged once.
//
// Legs: ExecuteTransaction on each tenant's hostname, sent concurrently;
// GetAccountStatus on each tenant's hostname.
func TestTwoTenants_ConcurrentSameKeyMakesOneTransactionPerTenant(t *testing.T) {
	s, offerA, offerB := fundedPair(t, "/articles/raced")
	h, a, b := s.h, s.viewA(), s.viewB()
	onA, onB := callerVia(h, h.baseTransport, a.host), callerVia(h, h.baseTransport, b.host)

	reqA := claimedItemRequest(t, onA, "tx-raced-on-one-tenant", offerA)
	twice := raceBuys(t, s, []*forav1.TransactionRequest{reqA, reqA}, []executeCaller{onA, onA})
	sameResult(t, "the second of two identical concurrent requests", twice[1], twice[0])
	wantBalances(t, h.ctx, onA.client, a.host, oneBalance("9.95"))
	wantBalances(t, h.ctx, onB.client, b.host, oneBalance("10.00"))

	const otherPath = "/articles/raced-on-both"
	if err := s.push(a, "raced-on-both", otherPath); err != nil {
		t.Fatalf("push on tenant A: %v", err)
	}
	otherA := offerOn(t, h, onA.client, a.host, "https://"+h.siteDomain+otherPath, a.rate)
	const key = "tx-raced-on-both-tenants"
	both := raceBuys(t, s,
		[]*forav1.TransactionRequest{claimedItemRequest(t, onA, key, otherA), claimedItemRequest(t, onB, key, offerB)},
		[]executeCaller{onA, onB})
	if both[0].GetTransactionId() == both[1].GetTransactionId() || both[0].GetBillingId() == both[1].GetBillingId() {
		t.Fatalf("the two tenants answered one purchase (%q, %q)", both[0].GetTransactionId(), both[0].GetBillingId())
	}
	wantBalances(t, h.ctx, onA.client, a.host, oneBalance("9.90"))
	wantBalances(t, h.ctx, onB.client, b.host, oneBalance("9.93"))
}

// TestTwoTenants_OtherTenantsOfferIsRefusedAndLeavesNoClaim buys tenant A's
// offer on tenant A under a key, then sends the same offer under the same key
// to tenant B's hostname. The recipient check refuses it invalid_argument,
// because the offer names tenant A. Tenant B's balance has not moved. A
// purchase of tenant B's own offer on tenant B under the same key then
// succeeds: neither tenant A's claim nor the refused request left a claim on
// tenant B, since a claim would refuse it as already_exists. Tenant B is
// charged for that purchase only.
//
// Legs: ExecuteTransaction on tenant A's hostname, then twice on tenant B's;
// GetAccountStatus on each tenant's hostname after the refusal and after the
// last purchase.
func TestTwoTenants_OtherTenantsOfferIsRefusedAndLeavesNoClaim(t *testing.T) {
	s, offerA, offerB := fundedPair(t, "/articles/misaddressed")
	h, a, b := s.h, s.viewA(), s.viewB()
	onA, onB := callerVia(h, h.baseTransport, a.host), callerVia(h, h.baseTransport, b.host)
	const key = "tx-misaddressed"
	delivered(t, "purchase on tenant A", buyWith(t, h.ctx, onA.client, a.host, claimedItemRequest(t, onA, key, offerA)))

	resp, err := onB.client.ExecuteTransaction(h.ctx, connect.NewRequest(claimedItemRequest(t, onB, key, offerA)))
	assertConnectError(t, err, connect.CodeInvalidArgument, "addressed to a different Exchange")
	if resp != nil {
		t.Fatalf("tenant B answered tenant A's offer: %v", resp.Msg)
	}
	wantBalances(t, h.ctx, onA.client, a.host, oneBalance("9.95"))
	wantBalances(t, h.ctx, onB.client, b.host, oneBalance("10.00"))

	delivered(t, "tenant B's own offer under the same key",
		buyWith(t, h.ctx, onB.client, b.host, claimedItemRequest(t, onB, key, offerB)))
	wantBalances(t, h.ctx, onA.client, a.host, oneBalance("9.95"))
	wantBalances(t, h.ctx, onB.client, b.host, oneBalance("9.93"))
}
