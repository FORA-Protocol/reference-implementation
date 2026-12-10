//go:build integration

package transport_test

import (
	"testing"

	"connectrpc.com/connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// TestRegister_SeatWithoutLedgerNamespace_Unavailable: a seat whose ledger
// namespace is not assigned yet cannot create an account or move money, so
// Register answers Unavailable and writes nothing: no system-of-record account,
// no ledger account, no registration.
//
// The seat row is given a NULL namespace the way an upgraded deployment's rows
// get one (unassignLedgerNamespaces).
func TestRegister_SeatWithoutLedgerNamespace_Unavailable(t *testing.T) {
	h := newRegisterHarness(t)
	unassignLedgerNamespaces(t, h.pool)
	seat, err := repo.NewTenantReadRepo(sqlc.New(h.pool)).ByID(h.ctx, h.tenantID)
	if err != nil {
		t.Fatalf("read the seat: %v", err)
	}
	if seat.LedgerNamespace != nil {
		t.Fatalf("seat ledger namespace = %q, want NULL", *seat.LedgerNamespace)
	}

	a := h.newAgent(t, "no-namespace-agent.example")
	_, err = a.client.Register(h.ctx, connect.NewRequest(exchangetest.RegisterRequest(harnessExchangeDomain, nil, "")))
	if got := connect.CodeOf(err); got != connect.CodeUnavailable {
		t.Fatalf("Register on a seat without a ledger namespace = %v, want Unavailable (err=%v)", got, err)
	}
	assertNoRegistrationSideEffects(t, h, a)
	// The in-memory ledger ignores the namespace, so the seat is named by its
	// tenant alone; the first candidate id must hold no account.
	seatByTenant := billing.Seat{TenantID: h.tenantID}
	if _, err := h.billing.GetBalance(h.ctx, seatByTenant, "billing-ref-1", harnessCurrency); err == nil {
		t.Error("a ledger account exists for the first candidate id after a refused Register")
	}
}
