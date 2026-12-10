package billing_test

import (
	"context"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
)

// Account-registration cases of the adapter conformance suite (registered in
// runAdapterConformance, adapter_conformance_test.go): EnsureAgentAccount is
// the Register flow's ledger-account creation, keyed by billing_ref.

// confEnsureAgentAccount: EnsureAgentAccount succeeds, a repeat is a no-op, and
// the fresh account holds a zero balance. GetBalance and Authorize both key on
// the billing_ref now (ADR-021 D5), so reading with the same ref sees the
// account EnsureAgentAccount created (InMemory: the balances map key;
// TigerBeetle: AccountID(PrefixAgent, currency, salt+seat namespace+ref)).
func confEnsureAgentAccount(t *testing.T, f adapterFactory) {
	ctx := context.Background()
	a := f.new(conformanceSeed{})
	const ref = "billing-ref-fresh"
	if err := a.EnsureAgentAccount(ctx, seatAcct(ref)); err != nil {
		t.Fatalf("EnsureAgentAccount: %v", err)
	}
	if err := a.EnsureAgentAccount(ctx, seatAcct(ref)); err != nil {
		t.Fatalf("repeat EnsureAgentAccount must be a no-op success, got %v", err)
	}
	bal, err := a.GetBalance(ctx, confSeat, ref, confCurrency)
	if err != nil {
		t.Fatalf("GetBalance(%q): %v", ref, err)
	}
	if bal.Value.Sign() != 0 {
		t.Errorf("fresh agent account balance = %s, want 0", bal.Value.FloatString(4))
	}
}

// confEnsureAgentAccountFunded: ensuring over an account that already holds a
// funded balance is success AND leaves the balance untouched — a repeated
// registration must never zero an account. (The seeded "ag" account and a
// billing_ref are looked up under the same kind of key — the account handle.)
func confEnsureAgentAccountFunded(t *testing.T, f adapterFactory) {
	a := seedTen(t, f)
	if err := a.EnsureAgentAccount(context.Background(), seatAcct("ag")); err != nil {
		t.Fatalf("EnsureAgentAccount over funded account: %v", err)
	}
	assertBalance(t, a, "10.00")
}

// confEnsureAgentAccountEmptyRef: an empty billing_ref or an empty tenant is a
// caller bug and is rejected with an error, creating nothing.
func confEnsureAgentAccountEmptyRef(t *testing.T, f adapterFactory) {
	a := f.new(conformanceSeed{})
	if err := a.EnsureAgentAccount(context.Background(), seatAcct("")); err == nil {
		t.Fatal(`EnsureAgentAccount("") = nil, want error`)
	}
	if err := a.EnsureAgentAccount(context.Background(), billing.AgentAccount{BillingRef: "ag"}); err == nil {
		t.Fatal("EnsureAgentAccount with no tenant = nil, want error")
	}
}

// confSeatsDistinctRefs: two seats with distinct billing refs, as production
// mints them, keep separate balances: a credit on one seat does not show on
// the other. One ref on two seats is a persisted-ledger case, tested on the
// TigerBeetle adapter alone.
func confSeatsDistinctRefs(t *testing.T, f adapterFactory) {
	ctx := context.Background()
	a := f.new(conformanceSeed{})
	other := billing.Seat{TenantID: "conf-tenant-b", LedgerNamespace: "conf-tenant-b:"}
	accts := []billing.AgentAccount{seatAcct("ag-seat-a"), {Seat: other, BillingRef: "ag-seat-b"}}
	for _, acct := range accts {
		if err := a.EnsureAgentAccount(ctx, acct); err != nil {
			t.Fatalf("EnsureAgentAccount(%s): %v", acct.TenantID, err)
		}
	}
	if err := a.Credit(ctx, accts[0], mustAmount(t, "2.00", confCurrency), "conf-seat-fund"); err != nil {
		t.Fatalf("Credit on the first seat: %v", err)
	}
	for acct, want := range map[billing.AgentAccount]string{accts[0]: "2.00", accts[1]: "0"} {
		got, err := a.AvailableBalance(ctx, acct.Seat, acct.BillingRef, confCurrency)
		if err != nil {
			t.Fatalf("AvailableBalance(%s): %v", acct.TenantID, err)
		}
		if got.Value.Cmp(mustAmount(t, want, confCurrency).Value) != 0 {
			t.Errorf("AvailableBalance(%s) = %s, want %s", acct.TenantID, got.Value.FloatString(2), want)
		}
	}
}
