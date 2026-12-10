//go:build integration

package billing_test

import (
	"context"
	"errors"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tbtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
)

// (d) A hold belongs to the seat that took it. Record, Release and Refund
// called with another seat answer ErrUnknownBillingID and move nothing, also
// on a second adapter instance over the same cluster (a restart): the owner is
// read from the hold on the ledger, not from the process that created it.
func TestTigerBeetleSeats_HoldRefusedToAnotherSeat(t *testing.T) {
	salt := tbShared.Salt(t)
	first := tbtest.Adapter(t, tbClient, salt, confCurrency)
	confLedger().MustFundAgent(t, salt, seatA.LedgerNamespace, "ag", "10.00")
	ctx := context.Background()
	res, err := first.Authorize(ctx, billing.AuthorizeRequest{
		Seat: seatA, BillingRef: "ag", UnitCost: mustAmount(t, "1.00", confCurrency), Quantity: 1,
		IdempotencyKey: "own", ResourceOwnerID: seatOwner,
	})
	if err != nil || !res.Approved {
		t.Fatalf("Authorize on A = (%+v, %v), want approved", res, err)
	}

	restarted := tbtest.Adapter(t, tbClient, salt, confCurrency)
	assertRefusedToSeat(t, restarted, seatB, res.BillingID, true)
	// A's hold is still live: nothing settled, the gross still held.
	assertSeatBalance(t, restarted, seatA, "10.00")
	assertSeatAvailable(t, restarted, seatA, "9.00")

	if err := restarted.Record(ctx, seatA, res.BillingID, 1, "rec-a"); err != nil {
		t.Fatalf("Record on A after B was refused: %v", err)
	}
	assertSeatBalance(t, restarted, seatA, "9.00")
	// After settlement B still cannot reverse A's charge.
	err = restarted.Refund(ctx, seatB, res.BillingID, mustAmount(t, "0.50", confCurrency), "x", "ref-b2")
	if !errors.Is(err, billing.ErrUnknownBillingID) {
		t.Fatalf("Refund with B after Record = %v, want ErrUnknownBillingID", err)
	}
	assertSeatBalance(t, restarted, seatA, "9.00")
}

// assertRefusedToSeat calls Record, Release and, when withRefund, Refund on
// billingID with seat, and wants ErrUnknownBillingID from each.
func assertRefusedToSeat(t *testing.T, a billing.Adapter, seat billing.Seat, billingID string, withRefund bool) {
	t.Helper()
	ctx := context.Background()
	if err := a.Record(ctx, seat, billingID, 1, "rec-other"); !errors.Is(err, billing.ErrUnknownBillingID) {
		t.Errorf("Record with %s = %v, want ErrUnknownBillingID", seat.LedgerNamespace, err)
	}
	if err := a.Release(ctx, seat, billingID, "rel-other"); !errors.Is(err, billing.ErrUnknownBillingID) {
		t.Errorf("Release with %s = %v, want ErrUnknownBillingID", seat.LedgerNamespace, err)
	}
	if !withRefund {
		return
	}
	err := a.Refund(ctx, seat, billingID, mustAmount(t, "0.50", confCurrency), "x", "ref-other")
	if !errors.Is(err, billing.ErrUnknownBillingID) {
		t.Errorf("Refund with %s = %v, want ErrUnknownBillingID", seat.LedgerNamespace, err)
	}
}

// (d) A hold belongs to the process prefix that took it as well as the seat.
// Two adapters on one cluster with different process prefixes and the same
// seat namespace cannot record, release or refund each other's holds, and the
// refused calls move nothing.
func TestTigerBeetleSeats_HoldRefusedToAnotherProcessPrefix(t *testing.T) {
	salt := tbShared.Salt(t)
	owning := tbtest.Adapter(t, tbClient, salt+"-one", confCurrency)
	other := tbtest.Adapter(t, tbClient, salt+"-two", confCurrency)
	confLedger().MustFundAgent(t, salt+"-one", seatA.LedgerNamespace, "ag", "10.00")
	ctx := context.Background()
	res, err := owning.Authorize(ctx, billing.AuthorizeRequest{
		Seat: seatA, BillingRef: "ag", UnitCost: mustAmount(t, "1.00", confCurrency), Quantity: 1,
		IdempotencyKey: "own", ResourceOwnerID: seatOwner,
	})
	if err != nil || !res.Approved {
		t.Fatalf("Authorize = (%+v, %v), want approved", res, err)
	}

	assertRefusedToSeat(t, other, seatA, res.BillingID, true)
	assertSeatBalance(t, owning, seatA, "10.00")
	assertSeatAvailable(t, owning, seatA, "9.00")

	if err := owning.Record(ctx, seatA, res.BillingID, 1, "rec-own"); err != nil {
		t.Fatalf("Record by the owning adapter: %v", err)
	}
	err = other.Refund(ctx, seatA, res.BillingID, mustAmount(t, "0.50", confCurrency), "x", "ref-two")
	if !errors.Is(err, billing.ErrUnknownBillingID) {
		t.Fatalf("Refund from the other prefix after Record = %v, want ErrUnknownBillingID", err)
	}
	assertSeatBalance(t, owning, seatA, "9.00")
}

// (d) A hold created before holds carried a seat token has user_data_64 = 0,
// which is the token of the empty scope. Only the empty process prefix with
// the empty namespace (the production current seat of an upgraded deployment)
// settles and voids it. Another seat is refused, and so is the empty namespace
// under a non-empty process prefix.
func TestTigerBeetleSeats_LegacyHoldBelongsToEmptyNamespace(t *testing.T) {
	salt := tbShared.Salt(t)
	// The process prefix is empty, so a unique billing_ref keeps this test off
	// the accounts of other tests on the reset-less shared ledger.
	ref := salt + "-ag"
	a := tbtest.Adapter(t, tbClient, "", confCurrency)
	salted := tbtest.Adapter(t, tbClient, salt, confCurrency)
	current := billing.Seat{TenantID: "tenant-current"}
	led := confLedger()
	led.MustFundAgent(t, "", current.LedgerNamespace, ref, "10.00")
	agent := tbtest.MustAccountID(t, tigerbeetle.PrefixAgent, confCurrency, ref)
	owner := tbtest.MustAccountID(t, tigerbeetle.PrefixOwner, confCurrency,
		tigerbeetle.OwnerRevenuePrefix+seatOwner)
	ctx := context.Background()

	settled := led.LegacyHold(t, salt+"legacy-settle", agent, owner, mustMinor(t, "1.00"))
	assertRefusedToSeat(t, a, seatB, settled, false)
	assertRefusedToSeat(t, salted, current, settled, false)
	if err := a.Record(ctx, current, settled, 1, "rec"); err != nil {
		t.Fatalf("Record of the legacy hold with the empty namespace: %v", err)
	}
	assertRefBalance(t, a, current, ref, "9.00")

	voided := led.LegacyHold(t, salt+"legacy-void", agent, owner, mustMinor(t, "1.00"))
	assertRefusedToSeat(t, a, seatB, voided, false)
	assertRefusedToSeat(t, salted, current, voided, false)
	assertRefAvailable(t, a, current, ref, "8.00")
	if err := a.Release(ctx, current, voided, "rel"); err != nil {
		t.Fatalf("Release of the legacy hold with the empty namespace: %v", err)
	}
	assertRefAvailable(t, a, current, ref, "9.00")
}
