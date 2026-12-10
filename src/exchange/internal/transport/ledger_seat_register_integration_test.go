//go:build integration

package transport_test

import (
	"testing"

	connect "connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// Registration on two seats of one Exchange that charge on one real
// TigerBeetle cluster: seat A grants the environment's welcome credit
// (envCredit) and seat B its own (ownCredit). Register goes in through the RPC
// on the seat's hostname and the balance comes back through GetAccountStatus
// on the same hostname, so each leg is a protocol round-trip.

// tbTwoTenantRegister is twoTenantRegister charging on a TigerBeetle adapter
// salted with salt. adjust changes the server dependencies further.
func tbTwoTenantRegister(
	t *testing.T,
	salt string,
	adjust func(*exchangeServerDeps),
) (*registerHarness, *creditFailingAdapter) {
	t.Helper()
	h, _, fault := twoTenantRegisterWith(t, func(d *exchangeServerDeps) {
		d.bill = newTBAdapter(t, salt)
		adjust(d)
	})
	return h, fault
}

// credited is the balance list of an account holding amount in the harness
// currency.
func credited(amount string) map[string]string { return map[string]string{harnessCurrency: amount} }

// TestSeatLedger_WelcomeCreditOnEachSeatAndFundingStaysOnItsSeat registers one
// agent on both seats. Each seat's account status shows that seat's welcome
// credit. Funding seat A's account with 3.00 (tbtest, under seat A's
// namespace) raises seat A's balance to envCredit + 3 and leaves seat B's at
// ownCredit.
//
// Legs: Register and GetAccountStatus through the RPCs on each seat's
// hostname. The funding is a direct ledger credit, the only way to seed a
// ledger balance.
func TestSeatLedger_WelcomeCreditOnEachSeatAndFundingStaysOnItsSeat(t *testing.T) {
	salt := sharedTB.Salt(t)
	h, _ := tbTwoTenantRegister(t, salt, func(*exchangeServerDeps) {})
	a := newTenantAgent(t, h, "tb-two-seat-agent.example")
	clientA, clientB := tenantClient(h, tenantAHost, a), tenantClient(h, tenantBHost, a)

	refA := registerAt(t, h, a, tenantAHost)
	// Registered on seat A only: seat B knows no account, so it reports no
	// balance at all.
	requireNotFoundAt(t, h, a, tenantBHost)
	registerAt(t, h, a, tenantBHost)
	wantBalances(t, h.ctx, clientA, tenantAHost, credited(envCredit))
	wantBalances(t, h.ctx, clientB, tenantBHost, credited(ownCredit))

	fundTBAgent(t, salt, ledgerSeatOf(t, h.ctx, h.queries, h.tenantID).LedgerNamespace, refA, "3.00")
	wantBalances(t, h.ctx, clientA, tenantAHost, credited("5")) // envCredit "2" + 3.00
	wantBalances(t, h.ctx, clientB, tenantBHost, credited(ownCredit))
}

// registerRefAt registers a on the seat at host with that seat's digest and
// returns the billing_ref, or the error the RPC answered.
func registerRefAt(h *registerHarness, a *registerAgent, host string) (string, error) {
	resp, err := tenantClient(h, host, a).Register(h.ctx,
		connect.NewRequest(exchangetest.RegisterRequest(host, nil, tenantDigest(host))))
	if err != nil {
		return "", err
	}
	return resp.Msg.GetBillingRef(), nil
}

// TestSeatLedger_ConcurrentRegistersOnOneSeatGrantOneWelcomeCredit sends two
// first registrations of one agent to seat B at once. The billing_ref
// generator holds both until both are past the fast path, so they overlap by
// construction. Both succeed with the one stored billing_ref, and seat B's
// balance is its welcome credit once. Seat A still knows no account.
//
// Legs: both Registers and the GetAccountStatus reads through the RPCs on the
// seats' hostnames.
func TestSeatLedger_ConcurrentRegistersOnOneSeatGrantOneWelcomeCredit(t *testing.T) {
	h, _ := tbTwoTenantRegister(t, sharedTB.Salt(t), func(d *exchangeServerDeps) {
		d.billingRefGen = barrierRefGen(2)
	})
	a := newTenantAgent(t, h, "tb-concurrent-agent.example")

	refs := make([]string, 2)
	errs := raceAll(
		func() (err error) { refs[0], err = registerRefAt(h, a, tenantBHost); return err },
		func() (err error) { refs[1], err = registerRefAt(h, a, tenantBHost); return err },
	)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent Register %d on seat B: %v", i, err)
		}
	}
	if refs[0] != refs[1] {
		t.Fatalf("concurrent Registers answered %q and %q, want the one stored billing_ref", refs[0], refs[1])
	}
	wantBalances(t, h.ctx, tenantClient(h, tenantBHost, a), tenantBHost, credited(ownCredit))
	requireNotFoundAt(t, h, a, tenantAHost)
}

// TestSeatLedger_FailedCreditLeavesNoRegistrationAndTheRetryGrantsOnce fails
// the welcome credit of a first registration on seat B (the Credit fault
// switch over the real adapter). The failing Credit reaches the ledger first,
// so the grant lands and only its answer is lost. Register fails, and seat B
// knows no account. The retry succeeds and its grant finds the one already
// posted, so the balance is the credit once, and a further Register changes
// nothing.
//
// Legs: Register and GetAccountStatus through the RPCs on seat B's hostname.
func TestSeatLedger_FailedCreditLeavesNoRegistrationAndTheRetryGrantsOnce(t *testing.T) {
	h, fault := tbTwoTenantRegister(t, sharedTB.Salt(t), func(*exchangeServerDeps) {})
	a := newTenantAgent(t, h, "tb-retry-agent.example")
	clientB := tenantClient(h, tenantBHost, a)

	fault.afterCredit = true
	fault.failures.Store(1)
	_, err := clientB.Register(
		h.ctx,
		connect.NewRequest(exchangetest.RegisterRequest(tenantBHost, nil, testutil.RevisedTermsDigest)),
	)
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("Register on seat B with a failing credit = %v, want Internal", err)
	}
	requireNotFoundAt(t, h, a, tenantBHost)

	ref := registerAt(t, h, a, tenantBHost)
	wantBalances(t, h.ctx, clientB, tenantBHost, credited(ownCredit))
	if again := registerAt(t, h, a, tenantBHost); again != ref {
		t.Fatalf("repeat Register on seat B = %q, want %q", again, ref)
	}
	wantBalances(t, h.ctx, clientB, tenantBHost, credited(ownCredit))
}
