//go:build integration

package transport_test

import (
	"maps"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/google/uuid"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// One publisher sells one site through two tenants of one deployment
// (startPublisherConsole and alsoSoldOn): tenant A is the transaction
// harness's tenant and tenant B is served beside it, both charging on one real
// TigerBeetle cluster, each with its own console. The agent is registered and
// funded on both. Purchases and reports go through the RPCs on a tenant's
// hostname; the publisher's reads go through that tenant's signed console
// routes.

// wantDenialsOn checks the seller's denial counts on the console of tenant p,
// over the period around the Exchange clock, against want.
func wantDenialsOn(t *testing.T, p *publisherConsole, s seller, want map[string]float64) {
	t.Helper()
	if got := denialsOf(t, p.totalsIn(t, s, aroundClock(p.clk))); !maps.Equal(got, want) {
		t.Fatalf("denials on tenant %s = %v, want %v", p.seatID, got, want)
	}
}

// TestTwoTenantsConsole_DenialIsCountedOnTheTenantThatRefused buys a page on
// tenant A for more than the agent's balance: tenant A denies it
// INSUFFICIENT_BALANCE. Tenant A's revenue read counts that denial and tenant
// B's counts none. The same denial on tenant B is then counted on tenant B,
// and tenant A still counts only its own.
//
// Legs: PushResources, DiscoverResources and ExecuteTransaction on each
// tenant's hostname; the console's revenue totals route on each tenant.
func TestTwoTenantsConsole_DenialIsCountedOnTheTenantThatRefused(t *testing.T) {
	a := startPublisherConsole(t, 0)
	s := a.newSeller(t, "stoa")
	b := a.alsoSoldOn(t, s, 0)
	h := a.h
	insufficient := only(forav1.DenialReason_DENIAL_REASON_INSUFFICIENT_BALANCE)

	offerA := a.offerFor(t, s, pathFor(1), seedPricedTermEst(overBudgetEst))
	resp, err := executeClaimedAs(t, h, h.defaultCaller(), newTxKey(), offerA)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_INSUFFICIENT_BALANCE)
	wantDenialsOn(t, a, s, insufficient)
	wantDenialsOn(t, b, s, map[string]float64{})

	offerB := b.offerOnB(t, s, pathFor(2), seedPricedTermEst(overBudgetEst))
	resp, err = executeClaimedAs(t, h, callerVia(h, h.baseTransport, tenantBDomain()), newTxKey(), offerB)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_INSUFFICIENT_BALANCE)
	wantDenialsOn(t, a, s, insufficient)
	wantDenialsOn(t, b, s, insufficient)
}

// TestTwoTenantsLifecycle_SuspendedTenantKeepsItsOldBusinessAndTheOtherTenantWorks
// buys one page on tenant A and is issued an offer for a second, then suspends
// tenant A while tenant B stays active.
//
//   - Tenant A refuses the purchase of the second offer with the suspended
//     kind, and still serves the claimed retry of the first purchase.
//   - Tenant A accepts the agent's usage report for the first purchase, and the
//     publisher's history read on tenant A's console lists it and its
//     evidence read answers for it.
//   - Tenant B registers a new agent, sells, and accepts a report for that sale.
//   - Resumed, tenant A sells the second offer under the key it refused. That
//     purchase succeeding also shows that the refusal took no claim.
//
// Legs: ExecuteTransaction, ReportUsage and Register on each tenant's
// hostname; the console's transaction list and transaction detail routes on
// tenant A. The tenant's state is set through the production provisioning
// repository, because no public route changes it yet.
func TestTwoTenantsLifecycle_SuspendedTenantKeepsItsOldBusinessAndTheOtherTenantWorks(t *testing.T) {
	a := startPublisherConsole(t, 0)
	s := a.newSeller(t, "stoa")
	b := a.alsoSoldOn(t, s, 0)
	h, caller := a.h, a.h.defaultCaller()
	bought := a.offerFor(t, s, pathFor(1), seedPricedTerm())
	unused := a.offerFor(t, s, pathFor(2), seedPricedTerm())
	first, err := executeClaimedAs(t, h, caller, "tx-before", bought)
	if err != nil {
		t.Fatalf("purchase before the suspension: %v", err)
	}
	completed := exchangetest.Delivered(t, first.Msg, s.domain+pathFor(1))

	setTenantStatusOf(t, h.pool, h.tenantID, repo.TenantStatusSuspended)
	_, err = executeClaimedAs(t, h, caller, "tx-new", unused)
	assertTenantRefusal(t, h, err, kindTenantSuspended)
	retry, err := executeClaimedAs(t, h, caller, "tx-before", bought)
	if err != nil {
		t.Fatalf("the claimed retry on the suspended tenant: %v", err)
	}
	sameResult(t, "the claimed retry on the suspended tenant", singleResultItem(t, retry), completed)
	assertSuspendedTenantServesItsPublisher(t, a, s, completed)
	assertOtherTenantWorks(t, b, s)

	setTenantStatusOf(t, h.pool, h.tenantID, repo.TenantStatusActive)
	again, err := executeClaimedAs(t, h, caller, "tx-new", unused)
	if err != nil {
		t.Fatalf("a purchase on tenant A after the resume: %v", err)
	}
	exchangetest.Delivered(t, again.Msg, s.domain+pathFor(2))
}

// assertSuspendedTenantServesItsPublisher checks that the suspended tenant a
// accepts the agent's report for completed, and that its console lists
// completed and answers its evidence read.
func assertSuspendedTenantServesItsPublisher(
	t *testing.T, a *publisherConsole, s seller, completed *forav1.TransactionResultItem,
) {
	t.Helper()
	if err := a.report(t, completed, 1); err != nil {
		t.Fatalf("a usage report on the suspended tenant: %v", err)
	}
	rows := rowsOf(t, a.transactionsPage(t, s, "", 0, ""), "transactions")
	if len(rows) != 1 || field(t, rows[0], "transaction_id") != completed.GetTransactionId() {
		t.Fatalf("the suspended tenant's history lists %v, want the one purchase", rows)
	}
	if d := a.detail(t, s, completed.GetTransactionId()); d.Evidence.TransactionID != completed.GetTransactionId() {
		t.Fatalf("the suspended tenant's evidence is for %q, want %q",
			d.Evidence.TransactionID, completed.GetTransactionId())
	}
}

// assertOtherTenantWorks checks that tenant b, active beside a suspended
// tenant, registers a new agent, sells to the harness agent, and accepts the
// agent's report for that sale.
func assertOtherTenantWorks(t *testing.T, b *publisherConsole, s seller) {
	t.Helper()
	h, host := b.h, tenantBDomain()
	_, newcomerPriv := h.addCallerWithKey(t, "agent-newcomer", "AGENT")
	if ref := registerCallerAt(t, h.ctx, clientAs(h, host, "agent-newcomer", newcomerPriv), host); ref == "" {
		t.Fatal("tenant B registered the new agent with no billing_ref")
	}
	sold := b.sellOnB(t, s, pathFor(3), seedPricedTerm())
	_, err := clientAt(h, host).ReportUsage(h.ctx, connect.NewRequest(exchangetest.UsageReport(
		host, "r-"+uuid.NewString(), sold.GetTransactionId(), sold.GetBillingId(), &forav1.Usage{ConsumedQuantity: 1})))
	if err != nil {
		t.Fatalf("a usage report on tenant B: %v", err)
	}
}
