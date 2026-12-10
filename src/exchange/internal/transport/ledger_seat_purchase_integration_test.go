//go:build integration

package transport_test

import (
	"context"
	"net/http"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tbtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
)

// Purchases on two seats of one Exchange, charged on one real TigerBeetle
// cluster. The harness caller holds an account on each seat. Every purchase
// goes in through ExecuteTransaction on the seat's hostname, and every balance
// comes back through GetAccountStatus on a seat's hostname, so each leg is a
// protocol round-trip. Only the funding is arranged below the RPCs, through
// tbtest under the seat's namespace: the operator's manual credit is the only
// way to seed a ledger balance.

// buyOn executes req on the seat at host, through base, and returns its one
// result item.
func buyOn(
	t *testing.T,
	s *tbSeatPair,
	base http.RoundTripper,
	host string,
	req *forav1.TransactionRequest,
) *forav1.TransactionResultItem {
	t.Helper()
	return buyWith(t, s.h.ctx, callerVia(s.h, base, host).client, host, req)
}

// buyWith executes req through client, addressed to the seat at host, and
// returns its one result item.
func buyWith(
	t *testing.T,
	ctx context.Context,
	client foraconnect.ExchangeServiceClient,
	host string,
	req *forav1.TransactionRequest,
) *forav1.TransactionResultItem {
	t.Helper()
	resp, err := client.ExecuteTransaction(ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("buy on %s: %v", host, err)
	}
	return singleResultItem(t, resp)
}

// pushedOffer pushes one priced page to the seat v and returns the offer the
// seat discovers for it.
func (s *tbSeatPair) pushedOffer(t *testing.T, v tenantView, path string) *forav1.Offer {
	t.Helper()
	if err := s.push(v, "page", path); err != nil {
		t.Fatalf("push on %s: %v", v.host, err)
	}
	return offerOn(t, s.h, clientAt(s.h, v.host), v.host, "https://"+s.h.siteDomain+path, v.rate)
}

// TestSeatLedger_PurchaseOnOneSeatLeavesTheOtherSeatsBalance runs on a
// deployment billing in two currencies. Seat A's account holds 10.00 in each
// and seat B's holds nothing at first.
//
//   - Negative: a purchase on seat B is denied INSUFFICIENT_BALANCE, although
//     the same agent holds money on seat A, and seat A's balances do not move.
//   - Seat B is then funded with 4.00 in each currency. One batch on seat A buys
//     one page in each currency at 0.05; seat A drops to 9.95 in each, and seat
//     B still reports 4.00 in each.
//
// It runs twice: with both seats created after the namespace column (each has
// tenant_id + ":"), and in the upgraded shape, where seat A has the empty
// namespace the one-time step gives the current seat and seat B its own.
func TestSeatLedger_PurchaseOnOneSeatLeavesTheOtherSeatsBalance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		upgraded bool
	}{
		{"both seats created after the column", false},
		{"seat A upgraded with the empty namespace", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTBSeatPair(t, mcCurrencies()...)
			if tc.upgraded {
				s.upgradeSeatA(t)
			}
			h := s.h
			a, b := s.viewA(), s.viewB()
			clientA, clientB := clientAt(h, a.host), clientAt(h, b.host)
			s.fund(t, h.tenantID, h.billingRef, "10.00")

			offerB := s.pushedOffer(t, b, "/articles/on-seat-b")
			denied := buyOn(
				t,
				s,
				h.baseTransport,
				b.host,
				claimedItemRequest(t, callerVia(h, h.baseTransport, b.host), "tx-unfunded-b", offerB),
			)
			if denied.GetDenialReason() != forav1.DenialReason_DENIAL_REASON_INSUFFICIENT_BALANCE {
				t.Fatalf("purchase on unfunded seat B: denial %v, want INSUFFICIENT_BALANCE", denied.GetDenialReason())
			}
			wantBalances(t, h.ctx, clientA, a.host, s.inEach("10.00"))
			wantBalances(t, h.ctx, clientB, b.host, s.inEach("0"))

			s.fund(t, s.tenantB, s.refB, "4.00")
			first, second := seedTwoPaidCurrencies(t, h)
			for _, item := range execTwoItemBatch(t, h, first, second, "tx-two-currencies-on-a").GetItems() {
				if item.GetRetrievalEndpoint() == "" {
					t.Fatalf("item %q on seat A denied: %v", item.GetOfferId(), item.GetDenialReason())
				}
			}
			wantBalances(t, h.ctx, clientA, a.host, s.inEach("9.95"))
			wantBalances(t, h.ctx, clientB, b.host, s.inEach("4.00"))
		})
	}
}

// TestSeatLedger_ReplayAfterRestartSettlesOnceAndTheSameKeyOnTheOtherSeatIsItsOwn
// buys a page on seat A at 0.05, then buys seat B's offer for the same page at
// 0.07 on seat B under the same request idempotency key. Both requests carry
// the request-level proof, so each takes a request claim on its own seat. Seat
// B's purchase is a separate purchase with its own transaction and billing id,
// so its own hold, charged to seat B only. Both requests are then sent again
// to a restarted Exchange: each seat replays its own stored answer, and
// neither seat is charged a second time.
//
// Legs: each purchase and each replay go in through ExecuteTransaction (the
// replays on a second Exchange process over the same database and the same
// ledger); balances come back through GetAccountStatus on each seat. That no
// hold is left pending is read on the ledger itself, because no public surface
// reports a pending hold.
func TestSeatLedger_ReplayAfterRestartSettlesOnceAndTheSameKeyOnTheOtherSeatIsItsOwn(t *testing.T) {
	s := newTBSeatPair(t, e2eTBCurrency)
	h := s.h
	a, b := s.viewA(), s.viewB()
	s.fund(t, h.tenantID, h.billingRef, "10.00")
	s.fund(t, s.tenantB, s.refB, "10.00")
	offerA := s.pushedOffer(t, a, "/articles/replayed")
	offerB := s.pushedOffer(t, b, "/articles/replayed")

	const key = "tx-same-key-on-both-seats"
	reqA := claimedItemRequest(t, callerVia(h, h.baseTransport, a.host), key, offerA)
	reqB := claimedItemRequest(t, callerVia(h, h.baseTransport, b.host), key, offerB)
	first := buyOn(t, s, h.baseTransport, a.host, reqA)
	onB := buyOn(t, s, h.baseTransport, b.host, reqB)
	for host, item := range map[string]*forav1.TransactionResultItem{a.host: first, b.host: onB} {
		if item.GetRetrievalEndpoint() == "" {
			t.Fatalf("purchase on %s denied: %v", host, item.GetDenialReason())
		}
	}
	if onB.GetBillingId() == first.GetBillingId() || onB.GetTransactionId() == first.GetTransactionId() {
		t.Fatalf("seat B answered seat A's purchase (%q, %q), want its own", onB.GetTransactionId(), onB.GetBillingId())
	}

	restarted := restartExchange(t, h)
	for _, c := range []struct {
		host     string
		req      *forav1.TransactionRequest
		original *forav1.TransactionResultItem
	}{{a.host, reqA, first}, {b.host, reqB, onB}} {
		replay := buyOn(t, s, restarted.baseTransport, c.host, c.req)
		if replay.GetTransactionId() != c.original.GetTransactionId() || replay.GetBillingId() != c.original.GetBillingId() {
			t.Fatalf("replay on %s after restart = (%q, %q), want the original (%q, %q)", c.host,
				replay.GetTransactionId(), replay.GetBillingId(), c.original.GetTransactionId(), c.original.GetBillingId())
		}
	}
	wantBalances(t, h.ctx, clientAt(h, a.host), a.host, map[string]string{e2eTBCurrency: "9.95"})
	wantBalances(t, h.ctx, clientAt(h, b.host), b.host, map[string]string{e2eTBCurrency: "9.93"})

	led := tbLedger()
	for tenantID, ref := range map[string]string{h.tenantID: h.billingRef, s.tenantB: s.refB} {
		ns := ledgerSeatOf(t, h.ctx, h.queries, tenantID).LedgerNamespace
		id := tbtest.MustAccountID(t, tigerbeetle.PrefixAgent, led.Currency(t), tigerbeetle.Scope(s.salt, ns)+ref)
		if pending := led.PendingBalance(t, id); pending != 0 {
			t.Errorf("seat %s account has %d pending, want 0: every hold is settled", tenantID, pending)
		}
	}
}
