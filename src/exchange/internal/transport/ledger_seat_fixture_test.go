//go:build integration

package transport_test

import (
	"context"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// ledgerSeatOf is the seat tenantID as the billing port names it. Its ledger
// namespace is read through the production tenant repository, because no
// public surface reports a seat's namespace.
func ledgerSeatOf(t testing.TB, ctx context.Context, q sqlc.Querier, tenantID string) billing.Seat {
	t.Helper()
	row, err := repo.NewTenantReadRepo(q).ByID(ctx, tenantID)
	if err != nil {
		t.Fatalf("read seat %s: %v", tenantID, err)
	}
	seat, err := billing.SeatOf(row.ID, row.LedgerNamespace)
	if err != nil {
		t.Fatalf("seat %s: %v", tenantID, err)
	}
	return seat
}

// ledgerSeat is the harness seat as the billing port names it.
func (h *testHarness) ledgerSeat() billing.Seat {
	return ledgerSeatOf(h.t, h.ctx, h.queries, h.tenantID)
}

// account is ref's account on the harness seat.
func (h *testHarness) account(t testing.TB, ref string) billing.AgentAccount {
	return billing.AgentAccount{Seat: ledgerSeatOf(t, h.ctx, h.queries, h.tenantID), BillingRef: ref}
}

// ledgerSeat is the harness seat as the billing port names it.
func (h *registerHarness) ledgerSeat(t testing.TB) billing.Seat {
	return ledgerSeatOf(t, h.ctx, h.queries, h.tenantID)
}

// account is ref's account on the harness seat.
func (h *registerHarness) account(t testing.TB, ref string) billing.AgentAccount {
	return billing.AgentAccount{Seat: h.ledgerSeat(t), BillingRef: ref}
}

// account is ref's account on the harness seat.
func (h *pushHarness) account(t testing.TB, ref string) billing.AgentAccount {
	return billing.AgentAccount{Seat: ledgerSeatOf(t, h.ctx, h.queries, h.tenantID), BillingRef: ref}
}
