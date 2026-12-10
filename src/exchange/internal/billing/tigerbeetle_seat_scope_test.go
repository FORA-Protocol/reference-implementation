//go:build integration

package billing_test

import (
	"context"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
)

// The empty namespace and a namespaced seat never derive the same id. Without a
// separator between the namespace and the business id, the empty namespace with
// owner "revenue:acme" and the namespace "revenue:" with owner "acme" hash the
// same text, so their revenue lands in one account. The tenant id "revenue" is
// a valid tenant id, so this pair can exist.
var (
	legacySeat  = billing.Seat{TenantID: "tenant-current"}
	revenueSeat = billing.Seat{TenantID: "revenue", LedgerNamespace: "revenue:"}
)

// Two purchases of 1.00 and 2.00 land in two separate owner accounts.
func TestTigerBeetleSeats_LegacyAndNamespacedOwnersDoNotCollide(t *testing.T) {
	a, salt := seatAdapter(t)
	led := confLedger()
	led.MustFundAgent(t, salt, legacySeat.LedgerNamespace, "ag-legacy", "10.00")
	led.MustFundAgent(t, salt, revenueSeat.LedgerNamespace, "ag-revenue", "10.00")

	chargeOwner(t, a, legacySeat, "ag-legacy", "revenue:acme", "1.00")
	chargeOwner(t, a, revenueSeat, "ag-revenue", "acme", "2.00")

	led.AssertOwnerPlatformSplit(t, salt, legacySeat.LedgerNamespace, "revenue:acme",
		mustMinor(t, "0.90"), mustMinor(t, "0.10"))
	led.AssertOwnerPlatformSplit(t, salt, revenueSeat.LedgerNamespace, "acme",
		mustMinor(t, "1.80"), mustMinor(t, "0.20"))
}

// The same pair for agent accounts and credit transfers: the empty namespace
// with billing_ref "revenue:ag" and key "revenue:fund", and the namespace
// "revenue:" with billing_ref "ag" and key "fund". Each credit applies to its
// own account.
func TestTigerBeetleSeats_LegacyAndNamespacedAgentsDoNotCollide(t *testing.T) {
	a, _ := seatAdapter(t)
	ctx := context.Background()
	legacy := billing.AgentAccount{Seat: legacySeat, BillingRef: "revenue:ag"}
	namespaced := billing.AgentAccount{Seat: revenueSeat, BillingRef: "ag"}
	if err := a.Credit(ctx, legacy, mustAmount(t, "1.00", confCurrency), "revenue:fund"); err != nil {
		t.Fatalf("Credit on the empty namespace: %v", err)
	}
	if err := a.Credit(ctx, namespaced, mustAmount(t, "2.00", confCurrency), "fund"); err != nil {
		t.Fatalf("Credit on revenue:: %v", err)
	}
	assertRefBalance(t, a, legacySeat, "revenue:ag", "1.00")
	assertRefBalance(t, a, revenueSeat, "ag", "2.00")
}

// A business id, a transfer key or a process prefix with a NUL byte is
// refused: an unscoped input with a NUL byte could equal a namespaced one.
// The refused calls move nothing.
func TestTigerBeetleSeats_NULInIDRefused(t *testing.T) {
	a, salt := seatAdapter(t)
	confLedger().MustFundAgent(t, salt, seatA.LedgerNamespace, "ag", "10.00")
	ctx := context.Background()
	one := mustAmount(t, "1.00", confCurrency)
	if err := a.EnsureAgentAccount(ctx, billing.AgentAccount{Seat: seatA, BillingRef: "a\x00g"}); err == nil {
		t.Error("EnsureAgentAccount with a NUL billing_ref was accepted")
	}
	if err := a.Credit(ctx, billing.AgentAccount{Seat: seatA, BillingRef: "ag"}, one, "k\x00"); err == nil {
		t.Error("Credit with a NUL key was accepted")
	}
	res, err := a.Authorize(ctx, billing.AuthorizeRequest{
		Seat: seatA, BillingRef: "ag", UnitCost: one, Quantity: 1,
		IdempotencyKey: "k\x00", ResourceOwnerID: seatOwner,
	})
	if err == nil {
		t.Errorf("Authorize with a NUL key = %+v, want an error", res)
	}
	assertSeatBalance(t, a, seatA, "10.00")
	assertSeatAvailable(t, a, seatA, "10.00")
	if _, err := billing.NewTigerBeetleAdapter(billing.TigerBeetleOptions{
		Client: tbClient, Currencies: []string{confCurrency}, IDNamespace: "p\x00",
	}); err == nil {
		t.Error("NewTigerBeetleAdapter with a NUL id namespace was accepted")
	}
}
