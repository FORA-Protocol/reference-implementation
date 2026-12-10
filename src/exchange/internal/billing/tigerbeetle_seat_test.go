//go:build integration

package billing_test

import (
	"context"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tbtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
)

// Two seats on one ledger. Every id the TigerBeetle adapter derives starts with
// the process prefix and then the seat's ledger namespace, so the same
// billing_ref, the same resource owner and the same welcome key name different
// accounts and transfers on two seats. These tests drive that through the
// adapter on the real ledger; the owner, platform and liquidity accounts have
// no adapter read surface, so they are read through the shared tbtest ledger
// reads (Testing Doctrine §9 exception).

var (
	seatA = billing.Seat{TenantID: "tenant-a", LedgerNamespace: "tenant-a:"}
	seatB = billing.Seat{TenantID: "tenant-b", LedgerNamespace: "tenant-b:"}
)

const seatOwner = "owner-shared"

// seatAdapter is a TigerBeetle adapter on the shared cluster under a fresh
// process prefix, returned with that prefix.
func seatAdapter(t *testing.T) (billing.Adapter, string) {
	t.Helper()
	salt := tbShared.Salt(t)
	return tbtest.Adapter(t, tbClient, salt, confCurrency), salt
}

// assertSeatBalance asserts the settled balance of agent "ag" on seat.
func assertSeatBalance(t *testing.T, a billing.Adapter, seat billing.Seat, want string) {
	t.Helper()
	assertRefBalance(t, a, seat, "ag", want)
}

// assertRefBalance asserts the settled balance of agent ref on seat.
func assertRefBalance(t *testing.T, a billing.Adapter, seat billing.Seat, ref, want string) {
	t.Helper()
	bal, err := a.GetBalance(context.Background(), seat, ref, confCurrency)
	if err != nil {
		t.Fatalf("GetBalance(%s, %s): %v", seat.LedgerNamespace, ref, err)
	}
	if bal.Value.Cmp(mustAmount(t, want, confCurrency).Value) != 0 {
		t.Errorf("GetBalance(%s, %s) = %s, want %s", seat.LedgerNamespace, ref, bal.Value.FloatString(2), want)
	}
}

// assertSeatAvailable asserts the available balance of agent "ag" on seat.
func assertSeatAvailable(t *testing.T, a billing.Adapter, seat billing.Seat, want string) {
	t.Helper()
	assertRefAvailable(t, a, seat, "ag", want)
}

// assertRefAvailable asserts the available balance of agent ref on seat.
func assertRefAvailable(t *testing.T, a billing.Adapter, seat billing.Seat, ref, want string) {
	t.Helper()
	bal, err := a.AvailableBalance(context.Background(), seat, ref, confCurrency)
	if err != nil {
		t.Fatalf("AvailableBalance(%s, %s): %v", seat.LedgerNamespace, ref, err)
	}
	if bal.Value.Cmp(mustAmount(t, want, confCurrency).Value) != 0 {
		t.Errorf("AvailableBalance(%s, %s) = %s, want %s", seat.LedgerNamespace, ref, bal.Value.FloatString(2), want)
	}
}

// chargeOn authorizes gross on ref's account on seat, at a 10% fee to
// seatOwner, and records it.
func chargeOn(t *testing.T, a billing.Adapter, seat billing.Seat, ref, gross string) {
	t.Helper()
	chargeOwner(t, a, seat, ref, seatOwner, gross)
}

// chargeOwner authorizes gross on ref's account on seat, at a 10% fee to
// owner, and records it.
func chargeOwner(t *testing.T, a billing.Adapter, seat billing.Seat, ref, owner, gross string) {
	t.Helper()
	ctx := context.Background()
	res, err := a.Authorize(ctx, billing.AuthorizeRequest{
		Seat: seat, BillingRef: ref, UnitCost: mustAmount(t, gross, confCurrency), Quantity: 1,
		IdempotencyKey: "charge-" + ref, ResourceOwnerID: owner, FeeRateBps: 1000,
	})
	if err != nil || !res.Approved {
		t.Fatalf("Authorize on %s = (%+v, %v), want approved", seat.LedgerNamespace, res, err)
	}
	if err := a.Record(ctx, seat, res.BillingID, 1, "rec-"+ref); err != nil {
		t.Fatalf("Record on %s: %v", seat.LedgerNamespace, err)
	}
}

// (a) The same billing_ref on two seats is two accounts: a credit on seat A
// does not show on seat B. The shared conformance suite covers distinct refs
// per seat; one ref on two seats is TigerBeetle-only.
func TestTigerBeetleSeats_SameRefSeparateBalances(t *testing.T) {
	a, _ := seatAdapter(t)
	ctx := context.Background()
	for _, seat := range []billing.Seat{seatA, seatB} {
		if err := a.EnsureAgentAccount(ctx, billing.AgentAccount{Seat: seat, BillingRef: "ag"}); err != nil {
			t.Fatalf("EnsureAgentAccount(%s): %v", seat.LedgerNamespace, err)
		}
	}
	acctA := billing.AgentAccount{Seat: seatA, BillingRef: "ag"}
	if err := a.Credit(ctx, acctA, mustAmount(t, "5.00", confCurrency), "fund-a"); err != nil {
		t.Fatalf("Credit on A: %v", err)
	}
	assertSeatBalance(t, a, seatA, "5.00")
	assertSeatBalance(t, a, seatB, "0")
	assertSeatAvailable(t, a, seatB, "0")
}

// (b) The same resource owner sold on two seats: each seat's settlement
// credits its own owner revenue account and its own platform fee account.
func TestTigerBeetleSeats_SameOwnerSeparateRevenue(t *testing.T) {
	a, salt := seatAdapter(t)
	led := confLedger()
	led.MustFundAgent(t, salt, seatA.LedgerNamespace, "ag-a", "10.00")
	led.MustFundAgent(t, salt, seatB.LedgerNamespace, "ag-b", "10.00")

	chargeOn(t, a, seatA, "ag-a", "1.00")
	chargeOn(t, a, seatB, "ag-b", "2.00")

	led.AssertOwnerPlatformSplit(t, salt, seatA.LedgerNamespace, seatOwner, mustMinor(t, "0.90"), mustMinor(t, "0.10"))
	led.AssertOwnerPlatformSplit(t, salt, seatB.LedgerNamespace, seatOwner, mustMinor(t, "1.80"), mustMinor(t, "0.20"))
}

// (b) The welcome credits on two seats debit two different liquidity accounts.
func TestTigerBeetleSeats_WelcomeCreditsSeparateLiquidity(t *testing.T) {
	a, salt := seatAdapter(t)
	ctx := context.Background()
	grants := map[billing.Seat]string{seatA: "3.00", seatB: "4.00"}
	for seat, amount := range grants {
		acct := billing.AgentAccount{Seat: seat, BillingRef: "ag"}
		if err := a.Credit(
			ctx,
			acct,
			mustAmount(t, amount, confCurrency),
			billing.WelcomeCreditKey("ag", confCurrency),
		); err != nil {
			t.Fatalf("Credit on %s: %v", seat.LedgerNamespace, err)
		}
	}
	led := confLedger()
	for seat, amount := range grants {
		liquidity := tbtest.MustAccountID(t, tigerbeetle.PrefixPlatform, confCurrency,
			tigerbeetle.Scope(salt, seat.LedgerNamespace)+tigerbeetle.PlatformLiquidityID)
		if got, want := led.PostedBalance(t, liquidity), -mustMinor(t, amount); got != want {
			t.Errorf("liquidity on %s = %d, want %d", seat.LedgerNamespace, got, want)
		}
	}
}

// (c) The welcome slot is per seat: the same WelcomeCreditKey applies once on
// each seat, and a replay on a seat is a no-op.
func TestTigerBeetleSeats_WelcomeSlotPerSeat(t *testing.T) {
	a, _ := seatAdapter(t)
	ctx := context.Background()
	key := billing.WelcomeCreditKey("ag", confCurrency)
	for _, seat := range []billing.Seat{seatA, seatB} {
		acct := billing.AgentAccount{Seat: seat, BillingRef: "ag"}
		if err := a.Credit(ctx, acct, mustAmount(t, "1.00", confCurrency), key); err != nil {
			t.Fatalf("Credit on %s: %v", seat.LedgerNamespace, err)
		}
	}
	acctA := billing.AgentAccount{Seat: seatA, BillingRef: "ag"}
	if err := a.Credit(ctx, acctA, mustAmount(t, "2.00", confCurrency), key); err != nil {
		t.Fatalf("Credit replay on A: %v", err)
	}
	assertSeatBalance(t, a, seatA, "1.00")
	assertSeatBalance(t, a, seatB, "1.00")
}

// (e) The seat with the empty namespace, under the empty process prefix (the
// production current seat of an upgraded deployment), derives the unsalted ids
// byte for byte: the welcome credit lands on the pinned agent, liquidity and
// welcome-slot vectors, and a hold settled and a hold voided land on the
// pending, post and void ids the derivation produced before seats existed.
func TestTigerBeetleSeats_EmptyNamespaceKeepsUnsaltedIDs(t *testing.T) {
	const ref = "00000000-0000-4000-8000-000000000000"
	seat := billing.Seat{TenantID: "tenant-current"}
	a := tbtest.Adapter(t, tbClient, "", "EUR")
	led := tbtest.LedgerFor(t, tbClient, "EUR")
	ctx := context.Background()

	if err := a.Credit(ctx, billing.AgentAccount{Seat: seat, BillingRef: ref},
		mustAmount(t, "10.00", "EUR"), billing.WelcomeCreditKey(ref, "EUR")); err != nil {
		t.Fatalf("Credit: %v", err)
	}
	agent := mustDecodeID(t, "dbebb6a3df128036cb0992b4f0d2722e")
	if got := led.PostedBalance(t, agent); got != mustMinor(t, "10.00") {
		t.Errorf("pinned agent account posted = %d, want 10.00", got)
	}
	if got := led.PostedBalance(t, mustDecodeID(t, "f7f562042a214492e4ea9f06ee4ad7f7")); got != -mustMinor(t, "10.00") {
		t.Errorf("pinned liquidity account posted = %d, want -10.00", got)
	}
	assertTransferExists(t, "f7dc45b0cafa5954c43151fc768e1050") // the pinned welcome slot

	settled := authorizeEUR(t, a, seat, ref, "seat-e-auth")
	if settled != "9e54e4e646eabb1f076366d8ead32777" {
		t.Errorf("settled hold id = %s, want the unsalted pending id", settled)
	}
	if err := a.Record(ctx, seat, settled, 1, "seat-e-rec"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	assertTransferExists(t, "8b763b9e82f7835e06074562896dfb53") // its unsalted post id

	voided := authorizeEUR(t, a, seat, ref, "seat-e-void")
	if voided != "69ce17174f36efdcec1b7e440252dd9e" {
		t.Errorf("voided hold id = %s, want the unsalted pending id", voided)
	}
	if err := a.Release(ctx, seat, voided, "seat-e-rel"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	assertTransferExists(t, "7b4475d41b46ae875c311e9f3cd4c829") // its unsalted void id

	if got := led.PostedBalance(t, agent); got != mustMinor(t, "9.00") {
		t.Errorf("pinned agent account posted = %d, want 9.00", got)
	}
	if got := led.PendingBalance(t, agent); got != 0 {
		t.Errorf("pinned agent account pending = %d, want 0", got)
	}
}

func authorizeEUR(t *testing.T, a billing.Adapter, seat billing.Seat, ref, key string) string {
	t.Helper()
	res, err := a.Authorize(context.Background(), billing.AuthorizeRequest{
		Seat: seat, BillingRef: ref, UnitCost: mustAmount(t, "1.00", "EUR"), Quantity: 1,
		IdempotencyKey: key, ResourceOwnerID: seatOwner,
	})
	if err != nil || !res.Approved {
		t.Fatalf("Authorize(%s) = (%+v, %v), want approved", key, res, err)
	}
	return res.BillingID
}

func mustDecodeID(t *testing.T, hexID string) tigerbeetle.ID {
	t.Helper()
	id, err := tigerbeetle.DecodeID(hexID)
	if err != nil {
		t.Fatalf("DecodeID(%s): %v", hexID, err)
	}
	return id
}

func assertTransferExists(t *testing.T, hexID string) {
	t.Helper()
	if _, ok, err := tbClient.LookupTransfer(context.Background(), mustDecodeID(t, hexID)); err != nil || !ok {
		t.Errorf("transfer %s: found=%v err=%v, want it on the ledger", hexID, ok, err)
	}
}

// (f) A zero Seat is refused before any ledger call. The adapter here has no
// client at all, so any call that reached the ledger would panic.
func TestTigerBeetleSeats_ZeroSeatRefusedBeforeLedger(t *testing.T) {
	a, err := billing.NewTigerBeetleAdapter(billing.TigerBeetleOptions{Currencies: []string{confCurrency}})
	if err != nil {
		t.Fatalf("NewTigerBeetleAdapter: %v", err)
	}
	ctx := context.Background()
	var zero billing.Seat
	one := mustAmount(t, "1.00", confCurrency)
	for name, call := range map[string]func() error{
		"EnsureAgentAccount": func() error {
			return a.EnsureAgentAccount(ctx, billing.AgentAccount{BillingRef: "ag"})
		},
		"Credit": func() error { return a.Credit(ctx, billing.AgentAccount{BillingRef: "ag"}, one, "k") },
		"Authorize": func() error {
			_, err := a.Authorize(ctx, billing.AuthorizeRequest{
				BillingRef: "ag", UnitCost: one, Quantity: 1, IdempotencyKey: "k", ResourceOwnerID: seatOwner,
			})
			return err
		},
		"Record":  func() error { return a.Record(ctx, zero, "00000000000000000000000000000001", 1, "k") },
		"Release": func() error { return a.Release(ctx, zero, "00000000000000000000000000000001", "k") },
		"Refund": func() error {
			return a.Refund(ctx, zero, "00000000000000000000000000000001", one, "r", "k")
		},
		"GetBalance": func() error { _, err := a.GetBalance(ctx, zero, "ag", confCurrency); return err },
		"AvailableBalance": func() error {
			_, err := a.AvailableBalance(ctx, zero, "ag", confCurrency)
			return err
		},
		"OwnerSettlements": func() error {
			return a.Revenue().OwnerSettlements(ctx, billing.SettlementQuery{
				OwnerID: seatOwner, Currency: confCurrency, From: time.Unix(1, 0), To: time.Now(),
			}, func(billing.Settlement) error { return nil })
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); err == nil {
				t.Fatal("a zero Seat was accepted")
			}
		})
	}
}
