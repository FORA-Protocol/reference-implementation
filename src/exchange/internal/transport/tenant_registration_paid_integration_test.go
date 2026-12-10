//go:build integration

package transport_test

import (
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// The paid path charges the registration of the seat the request's Host
// selected. The harness caller is registered on seat A at bring-up; these tests
// buy from seat B, which sells its own catalog, and read the account back
// through GetAccountStatus on each seat's hostname. Each leg is a protocol
// round-trip: ExecuteTransaction and GetAccountStatus in, their answers out. The
// absence of a transaction row is read through the transaction repository,
// as the sibling denial tests do, because no RPC reads it.

// paidRig is a key rig with seat B, a priced resource on it, and the
// controllable system of record.
type paidRig struct {
	*keyRig
	accounts *sorControl
	tenantB  string
	uriB     string
}

func newPaidRig(t *testing.T) *paidRig {
	t.Helper()
	accounts := newSorControl()
	r := newKeyRigWithSoR(t, accounts)
	tenantB, siteB := r.addTenantB(t)
	return &paidRig{
		keyRig: r, accounts: accounts, tenantB: tenantB,
		uriB: r.pushAt(t, tenantBDomain(), tenantB, siteB, "/articles/paid-b"),
	}
}

// buyAt buys uri from the seat at host as the harness caller.
func (r *paidRig) buyAt(
	t *testing.T, host, uri, txID string,
) (*forav1.Offer, *connect.Response[forav1.TransactionResponse], error) {
	t.Helper()
	offer, err := r.offerAt(t, host, uri)
	if err != nil || offer == nil {
		t.Fatalf("discover %s at %s: %v", uri, host, err)
	}
	resp, err := executeClaimedAs(t, r.h, r.callerAt(host), txID, offer)
	return offer, resp, err
}

// statusAt reads the harness caller's account on the seat at host.
func (r *paidRig) statusAt(host string) (*forav1.GetAccountStatusResponse, error) {
	resp, err := clientAt(r.h, host).GetAccountStatus(r.h.ctx, connect.NewRequest(exchangetest.AccountStatusRequest(host)))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func TestTenantRegistration_PaidBuyOnATenantTheAgentNeverRegisteredOnIsRefused(t *testing.T) {
	r := newPaidRig(t)
	if _, err := r.statusAt(tenantBDomain()); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("status on B before registering there = %v, want NotFound", err)
	}

	offer, resp, err := r.buyAt(t, tenantBDomain(), r.uriB, "tx-unregistered-b")
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_ACCOUNT_NOT_REGISTERED)
	assertNoTransaction(t, r.h, derivedTxKey("tx-unregistered-b", offer))
	// The refusal did not reach seat A's account either.
	assertBalanceUnchanged(t, r.h)

	r.registerAt(t, tenantBDomain(), r.tenantB)
	_, resp, err = r.buyAt(t, tenantBDomain(), r.uriB, "tx-registered-b")
	if err != nil {
		t.Fatalf("buy on B after registering there: %v", err)
	}
	assertItemSucceeded(t, resp, "the buy on B after registering there")
	assertBalanceUnchanged(t, r.h)
}

func TestTenantRegistration_SwitchingOneTenantsAccountOffLeavesTheOther(t *testing.T) {
	r := newPaidRig(t)
	refB := r.registerAt(t, tenantBDomain(), r.tenantB)
	r.accounts.setActive(t, refB, false)

	// B's status still answers, inactive, with B's own reference and balance.
	statusB, err := r.statusAt(tenantBDomain())
	if err != nil {
		t.Fatalf("status on B after switching it off: %v", err)
	}
	if statusB.GetActive() || statusB.GetBillingRef() != refB || refB == r.h.billingRef ||
		len(statusB.GetBalances()) != 1 || !sameAmount(statusB.GetBalances()[0].GetAmount(), "10") {
		t.Errorf("status on B = %v, want inactive with ref %q and a balance of 10", statusB, refB)
	}
	offer, resp, err := r.buyAt(t, tenantBDomain(), r.uriB, "tx-inactive-b")
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_ACCOUNT_INACTIVE)
	assertNoTransaction(t, r.h, derivedTxKey("tx-inactive-b", offer))

	// A is untouched: active, and it still sells.
	statusA, err := r.statusAt(harnessExchangeDomain)
	if err != nil || !statusA.GetActive() || statusA.GetBillingRef() != r.h.billingRef {
		t.Fatalf("status on A = %v (%v), want active with ref %q", statusA, err, r.h.billingRef)
	}
	uriA := r.pushAt(t, harnessExchangeDomain, r.h.tenantID, r.h.siteDomain, "/articles/paid-a")
	_, resp, err = r.buyAt(t, harnessExchangeDomain, uriA, "tx-active-a")
	if err != nil {
		t.Fatalf("buy on A: %v", err)
	}
	assertItemSucceeded(t, resp, "the buy on A")
}
