//go:build integration

package transport_test

import (
	"errors"
	"testing"

	connect "connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tbtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// TestSeatLedger_UnassignedNamespaceRefusesPurchaseAndAccountStatus: a seat
// whose ledger namespace is NULL cannot move money or read a balance. The
// caller is registered and funded on the seat first; the seat's namespace is
// then made NULL the way an upgraded deployment's rows are
// (unassignLedgerNamespaces). After that, ExecuteTransaction and
// GetAccountStatus answer Unavailable, no transaction row is stored, and the
// ledger holds no pending hold and the same settled balance as before, under
// either namespace the seat could be resolved to.
//
// Legs: both refusals through the public RPCs. The absent transaction row is
// read through the production transaction repository, because no public
// transaction-read RPC exists. The hold and the balance are read on the ledger
// itself, because no public surface reports them while the seat refuses.
func TestSeatLedger_UnassignedNamespaceRefusesPurchaseAndAccountStatus(t *testing.T) {
	salt := sharedTB.Salt(t)
	h, _ := newTBHarness(t, salt, e2eFeeBps, harnessOptions{})
	ns := h.ledgerSeat().LedgerNamespace
	fundTBAgent(t, salt, ns, h.billingRef, "10.00")
	offer := pushDiscoverOffer(t, h, 20)

	unassignLedgerNamespaces(t, h.pool)

	_, err := h.exchangeClient.GetAccountStatus(h.ctx,
		connect.NewRequest(exchangetest.AccountStatusRequest(harnessExchangeDomain)))
	if got := connect.CodeOf(err); got != connect.CodeUnavailable {
		t.Fatalf("GetAccountStatus on a seat without a ledger namespace = %v, want Unavailable (err=%v)", got, err)
	}
	const key = "tx-unassigned-namespace"
	_, err = executeOfferRawWithID(t, h, offer, key)
	if got := connect.CodeOf(err); got != connect.CodeUnavailable {
		t.Fatalf("ExecuteTransaction on a seat without a ledger namespace = %v, want Unavailable (err=%v)", got, err)
	}

	if _, err := repo.NewTransactionRepo(h.queries).
		ByTenantAndIdempotencyKey(h.ctx, h.tenantID, derivedTxKey(key, offer)); !errors.Is(
		err,
		repo.ErrTransactionNotFound,
	) {
		t.Errorf("transaction row after a refused purchase: err = %v, want ErrTransactionNotFound", err)
	}
	led := tbLedger()
	for _, prefix := range []string{tigerbeetle.Scope(salt, ns), salt} {
		id := tbtest.MustAccountID(t, tigerbeetle.PrefixAgent, led.Currency(t), prefix+h.billingRef)
		if pending := led.PendingBalance(t, id); pending != 0 {
			t.Errorf("agent account under %q has %d pending after a refused purchase, want 0", prefix, pending)
		}
	}
	assertPosted(t, tigerbeetle.PrefixAgent, tigerbeetle.Scope(salt, ns), h.billingRef, "10.00")
}
