//go:build integration

package transport_test

import (
	"crypto/ed25519"
	"net/http"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/google/uuid"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
)

// One publisher sells the same site through two seats of one deployment, and
// both seats charge on one real TigerBeetle cluster. Each seat keeps its own
// publisher earnings and its own platform fee: the console's revenue read on a
// seat shows that seat's settlement and nothing of the other's.

// alsoSoldOn serves seat B beside the console's seat A and lists the seller's
// site on it, and returns seat B's console. Seat B is created the way
// exchangetest provisions a seat, at the platform fee feeBps, and its console
// reads revenue from the same TigerBeetle adapter that charges.
//
// Two inputs are arranged below the routes, because no route writes them: the
// payee's grant on seat B (the production grant port, as secondSeatFor does),
// and seat B's offer key in the transaction harness's key store.
func (p *publisherConsole) alsoSoldOn(t *testing.T, s seller, feeBps int32) *publisherConsole {
	t.Helper()
	h := p.h
	ex := exchangetest.Start(t, h.pool, exchangetest.Options{
		DirectoryURL: p.directory, ExchangeDomain: tenantBDomain(), ContributorHost: h.callerID,
		DirectoryClient: directoryClient(), Manifests: p.manifest.Manifests, Billing: p.ledger,
		LedgerCurrencies: []string{harnessCurrency}, FeeRateBps: feeBps, Clock: p.clk,
	})
	pub, ok := h.offerKey.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("the harness offer key is not Ed25519")
	}
	h.keystore.PutEd25519(repotest.SeatEd25519KeyRef(ex.SeatID), pub, h.offerKey)
	b := &publisherConsole{consoleFixture: p.over(t, ex, h.callerID), h: h, clk: p.clk, salt: p.salt, ledger: p.ledger}
	repotest.SeedGrant(t, b.ctx, b.pool, repo.PublisherGrant{
		TenantID: b.seatID, PublisherID: s.publisherID,
		OIDCIssuer: s.actor.OIDCIssuer, OIDCSubject: s.actor.OIDCSubject,
	})

	if status, body := saveSite(t, b.consoleFixture, s.actor, s.publisherID, s.domain); status != http.StatusOK {
		t.Fatalf("listing %s on seat B: status %d, body %v", s.domain, status, body)
	}
	// The site's document names both seats, each attesting the publisher.
	doc := publisherManifest(s.domain, s.publisherID, h.callerID)
	doc.Exchanges = append(doc.Exchanges,
		exchangetest.PublisherManifest(tenantBDomain(), h.callerID, s.domain, s.publisherID).GetExchanges()...)
	b.manifest.serve(s.domain, doc)
	if checked := checkDomain(t, b.consoleFixture, s.actor, s.publisherID, s.domain); checked["passed"] != true {
		t.Fatalf("CheckDomain(%s) on seat B did not verify the site: %v", s.domain, checked)
	}

	ref := registerCallerAt(t, h.ctx, clientAt(h, tenantBDomain()), tenantBDomain())
	fundTBAgent(t, p.salt, ledgerSeatOf(t, h.ctx, h.queries, b.seatID).LedgerNamespace, ref, "100.00")
	return b
}

// sellOnB pushes the seller's resource at path to seat B, discovers it there,
// and buys it through seat B, all through the public RPCs addressed to seat
// B's hostname. It returns the delivered item.
func (p *publisherConsole) sellOnB(
	t *testing.T, s seller, path string, term *forav1.LicenseTerm,
) *forav1.TransactionResultItem {
	t.Helper()
	h := p.h
	caller := callerVia(h, h.baseTransport, tenantBDomain())
	resp, err := caller.client.ExecuteTransaction(h.ctx, connect.NewRequest(
		claimedItemRequest(t, caller, "tx-"+uuid.NewString(), p.offerOnB(t, s, path, term))))
	if err != nil {
		t.Fatalf("buy %s%s on seat B: %v", s.domain, path, err)
	}
	return exchangetest.Delivered(t, resp.Msg, s.domain+path)
}

// offerOnB pushes the seller's resource at path to seat B and returns the
// offer seat B's discovery issues for it.
func (p *publisherConsole) offerOnB(t *testing.T, s seller, path string, term *forav1.LicenseTerm) *forav1.Offer {
	t.Helper()
	h := p.h
	host := tenantBDomain()
	if _, err := catalogClientAt(h, host).PushResources(h.ctx, connect.NewRequest(exchangetest.PushRequest(
		host,
		p.seatID,
		h.callerID,
		[]*forav1.ResourceEntry{{Domain: s.domain, Path: path, Terms: []*forav1.LicenseTerm{term}}},
	))); err != nil {
		t.Fatalf("push %s%s on seat B: %v", s.domain, path, err)
	}
	return offerOn(t, h, clientAt(h, host), host, "https://"+s.domain+path, term.GetPricing().GetRate())
}

// TestSeatLedger_PublisherRevenueIsReadPerSeat sells one publisher's site once
// on each seat at a 10% fee: 1.00 on seat A (fee 0.10, net 0.90) and 0.50 on
// seat B (fee 0.05, net 0.45). Each seat's console totals show only that
// seat's sale, and the ledger holds one owner revenue account and one platform
// fee account per seat, each with that seat's amounts.
//
// Legs: the publisher, its site and each seat's listing are written through
// the signed console routes; each sale goes PushResources, DiscoverResources
// and ExecuteTransaction on the seat's hostname, which settles on the real
// ledger; the totals come back through each seat's signed console revenue
// route, which reads that ledger. The per-seat owner and fee accounts are read
// on the ledger itself (tbtest.AssertOwnerPlatformSplit), because no public
// surface reports a single ledger account.
//
// If the seat namespace were dropped from the ledger ids, both seats would
// settle into one owner account and one fee account, so each seat's totals
// would show both sales.
func TestSeatLedger_PublisherRevenueIsReadPerSeat(t *testing.T) {
	a := startPublisherConsole(t, e2eFeeBps)
	s := a.newSeller(t, "stoa")
	b := a.alsoSoldOn(t, s, e2eFeeBps)

	a.sell(t, s, pathFor(1), seedPricedTermEst(20))
	b.sellOnB(t, s, pathFor(2), seedPricedTermEst(10))

	wantTotal(t, a.totals(t, s, consoleapi.GroupingDay, ""), "1", "0.1", "0.9", 1)
	wantTotal(t, b.totals(t, s, consoleapi.GroupingDay, ""), "0.5", "0.05", "0.45", 1)

	led := tbLedger()
	for _, seat := range []struct {
		console  *publisherConsole
		net, fee string
	}{{a, "0.90", "0.10"}, {b, "0.45", "0.05"}} {
		ns := ledgerSeatOf(t, a.h.ctx, a.h.queries, seat.console.seatID).LedgerNamespace
		led.AssertOwnerPlatformSplit(t, a.salt, ns, s.publisherID, led.Minor(t, seat.net), led.Minor(t, seat.fee))
	}
}
