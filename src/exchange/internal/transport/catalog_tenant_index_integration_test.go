//go:build integration

package transport_test

import (
	"math/big"
	"net/http"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// Each seat answers discovery and binds a purchase from its own catalog index.
// These tests serve two active seats from one Exchange, selected by Host: the
// harness seat (A) and seat B. Both store the same URI under different prices,
// so a lookup that read the other seat's index would answer with the other
// seat's price, bind the other seat's entry, or judge a relayed retry by the
// other seat's relay policy. Every leg goes in and comes back through the
// public RPCs. The persisted transaction is read back through the production
// transaction repository, because no public transaction-read RPC exists yet.

const (
	sharedPath  = "/articles/on-both-tenants"
	onlyAPath   = "/articles/only-on-tenant-a"
	onlyBPath   = "/articles/only-on-tenant-b"
	rateTenantA = "0.05"
	rateTenantB = "0.07"
)

// twoTenantCatalog is the harness seat and seat B, each with its own entry
// for sharedURI, and the harness caller registered and funded on both.
type twoTenantCatalog struct {
	h         *testHarness
	tenantB   string
	refB      string // the caller's billing_ref on seat B
	sharedURI string
	onlyAURI  string
	onlyBURI  string
}

// newTwoTenantCatalog pushes each seat's rows through the public RPC, to the
// seat the push's Host selects.
func newTwoTenantCatalog(t *testing.T) *twoTenantCatalog {
	t.Helper()
	p := newServedTenantPair(t)
	h, tenantB := p.h, p.tenantB
	c := &twoTenantCatalog{
		h: h, tenantB: tenantB,
		sharedURI: "https://" + h.siteDomain + sharedPath,
		onlyAURI:  "https://" + h.siteDomain + onlyAPath,
		onlyBURI:  "https://" + h.siteDomain + onlyBPath,
	}
	for _, row := range []struct {
		v               tenantView
		contentID, path string
	}{
		{p.viewA(), "shared", sharedPath},
		{p.viewA(), "only-a", onlyAPath},
		{p.viewB(), "shared", sharedPath},
		{p.viewB(), "only-b", onlyBPath},
	} {
		if err := p.push(row.v, row.contentID, row.path); err != nil {
			t.Fatalf("push %s on %s: %v", row.path, row.v.host, err)
		}
	}

	c.refB = registerCallerAt(t, h.ctx, clientAt(h, tenantBDomain()), tenantBDomain())
	if err := h.billing.Credit(
		h.ctx,
		billing.AgentAccount{Seat: ledgerSeatOf(t, h.ctx, h.queries, tenantB), BillingRef: c.refB},
		mustBillingAmount(t, "10.00", harnessCurrency),
		"fund-"+tenantB,
	); err != nil {
		t.Fatalf("fund the caller on seat B: %v", err)
	}
	return c
}

// seedPricedTermAt is seedPricedTerm at another rate.
func seedPricedTermAt(rate string) *forav1.LicenseTerm {
	term := seedPricedTerm()
	term.GetPricing().Rate = rate
	return term
}

// tenantView is one seat as these tests address it.
type tenantView struct {
	host string
	id   string
	ref  string
	rate string
}

func (c *twoTenantCatalog) viewA() tenantView {
	return tenantView{host: harnessExchangeDomain, id: c.h.tenantID, ref: c.h.billingRef, rate: rateTenantA}
}

func (c *twoTenantCatalog) viewB() tenantView {
	return tenantView{host: tenantBDomain(), id: c.tenantB, ref: c.refB, rate: rateTenantB}
}

// offerOn discovers uri on the seat at host through client and returns its one
// offer, checking that the offer names that seat and carries rate.
func offerOn(
	t *testing.T, h *testHarness, client foraconnect.ExchangeServiceClient, host, uri, rate string,
) *forav1.Offer {
	t.Helper()
	resp, err := discoverAt(h, client, host, uri)
	if err != nil {
		t.Fatalf("discover %s at %s: %v", uri, host, err)
	}
	offers := resp.GetOffers()
	if len(offers) != 1 {
		t.Fatalf("discover %s at %s: %d offers, want 1", uri, host, len(offers))
	}
	if got := offers[0].GetExchange(); got != host {
		t.Fatalf("offer from %s names %q", host, got)
	}
	if got := offers[0].GetPricing().GetRate(); got != rate {
		t.Fatalf("offer for %s at %s has rate %q, want that seat's %q", uri, host, got, rate)
	}
	return offers[0]
}

// assertNotInCatalog checks that the seat at host answers uri as absent from
// its catalog.
func assertNotInCatalog(t *testing.T, h *testHarness, client foraconnect.ExchangeServiceClient, host, uri string) {
	t.Helper()
	resp, err := discoverAt(h, client, host, uri)
	if err != nil {
		t.Fatalf("discover %s at %s: %v", uri, host, err)
	}
	group := resp.GetOfferGroups()[0]
	if len(group.GetOffers()) != 0 ||
		group.GetAbsenceReason() != forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_NOT_IN_CATALOG {
		t.Fatalf("%s answered %s with %v, want not in catalog", host, uri, group)
	}
}

// callerVia is the harness caller addressing the seat at host over base.
func callerVia(h *testHarness, base http.RoundTripper, host string) executeCaller {
	return callerOver(h, &http.Client{Transport: newSigningTransport(base, h.callerID, h.callerPriv)}, host)
}

// callerOver is the harness caller addressing the seat at host through
// client, which must sign as the harness caller. Two callers built over one
// client share its transport and its connections.
func callerOver(h *testHarness, client *http.Client, host string) executeCaller {
	return executeCaller{
		client:    foraconnect.NewExchangeServiceClient(client, "http://"+host, connect.WithGRPC()),
		requester: agentRequester(),
		priv:      h.callerPriv,
	}
}

// buyAndCheck buys offer on seat s through caller and checks that the stored
// transaction is seat s's, bound to that seat's entry and charged its rate,
// and that the seat's account was charged once. It returns the request and
// its answer, for a retry.
func buyAndCheck(
	t *testing.T, h *testHarness, caller executeCaller, s tenantView, offer *forav1.Offer,
) (*forav1.TransactionRequest, *forav1.TransactionResponse) {
	t.Helper()
	before := balanceOf(t, h, s.ref)
	req := claimedItemRequest(t, caller, "tx-"+uuid.NewString(), offer)
	resp, err := caller.client.ExecuteTransaction(h.ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("buy at %s: %v", s.host, err)
	}
	if item := singleResultItem(t, resp); item.GetRetrievalEndpoint() == "" {
		t.Fatalf("buy at %s delivered nothing: denial %v", s.host, item.GetDenialReason())
	}
	rec, err := repo.NewTransactionRepo(h.queries).
		ByTenantAndIdempotencyKey(h.ctx, s.id, derivedTxKey(req.GetIdempotencyKey(), offer))
	if err != nil {
		t.Fatalf("read the purchase at %s: %v", s.host, err)
	}
	if rec.TenantID != s.id {
		t.Fatalf("purchase at %s stored under seat %q, want %q", s.host, rec.TenantID, s.id)
	}
	entry, err := repo.NewCatalogRepo(h.queries).ByID(h.ctx, s.id, rec.ResourceID)
	if err != nil || entry.TenantID != s.id || entry.URI != offer.GetIdentity().GetCanonicalUrl() {
		t.Fatalf("purchase at %s bound resource %q (seat %q, err %v), want seat %q's entry",
			s.host, rec.ResourceID, entry.TenantID, err, s.id)
	}
	assertCharged(t, h, s, before, 1)
	return req, resp.Msg
}

// assertCharged checks that s's account holds before minus times its rate.
func assertCharged(t *testing.T, h *testHarness, s tenantView, before *big.Rat, times int64) {
	t.Helper()
	spent := new(big.Rat).Sub(before, balanceOf(t, h, s.ref))
	want := new(big.Rat).Mul(mustBillingAmount(t, s.rate, harnessCurrency).Value, big.NewRat(times, 1))
	if spent.Cmp(want) != 0 {
		t.Fatalf("seat %s charged %s, want %s", s.host, spent.FloatString(4), want.FloatString(4))
	}
}

func balanceOf(t *testing.T, h *testHarness, ref string) *big.Rat {
	t.Helper()
	bal, err := h.billing.GetBalance(h.ctx, h.ledgerSeat(), ref, harnessCurrency)
	if err != nil {
		t.Fatalf("balance of %s: %v", ref, err)
	}
	return bal.Value
}

func TestTenantCatalog_DiscoveryAnswersFromTheSelectedTenantsCatalog(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	clientA, clientB := clientAt(h, harnessExchangeDomain), clientAt(h, tenantBDomain())

	offerOn(t, h, clientA, harnessExchangeDomain, c.sharedURI, rateTenantA)
	offerOn(t, h, clientB, tenantBDomain(), c.sharedURI, rateTenantB)
	offerOn(t, h, clientA, harnessExchangeDomain, c.onlyAURI, rateTenantA)
	offerOn(t, h, clientB, tenantBDomain(), c.onlyBURI, rateTenantB)
	assertNotInCatalog(t, h, clientB, tenantBDomain(), c.onlyAURI)
	assertNotInCatalog(t, h, clientA, harnessExchangeDomain, c.onlyBURI)
}

// The same URI is sold on each seat from that seat's entry, and an exact retry
// on each seat replays that seat's answer without a second charge.
func TestTenantCatalog_EachTenantSellsAndReplaysItsOwnEntry(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	for _, s := range []tenantView{c.viewA(), c.viewB()} {
		t.Run(s.host, func(t *testing.T) {
			caller := callerVia(h, h.baseTransport, s.host)
			offer := offerOn(t, h, caller.client, s.host, c.sharedURI, s.rate)
			before := balanceOf(t, h, s.ref)
			req, first := buyAndCheck(t, h, caller, s, offer)

			retry, err := caller.client.ExecuteTransaction(h.ctx, connect.NewRequest(req))
			if err != nil {
				t.Fatalf("exact retry at %s: %v", s.host, err)
			}
			if !proto.Equal(retry.Msg, first) {
				t.Fatalf("retry at %s answered\n%v\nwant the stored\n%v", s.host, retry.Msg, first)
			}
			assertCharged(t, h, s, before, 1)
		})
	}
}

// The purchase binds the offer through the selected seat's own index, so an
// authentic seat B offer for a URI only seat A stores is content unavailable
// on seat B.
//
// The offer must reach the lookup. A purchase first refuses an offer that
// names another Exchange, and then checks the offer's signature against the
// selected seat's keys. So seat A's offer is renamed to seat B and signed
// again. In production that signature would fail on seat B, because the two
// seats sign with different keys. This harness gives every seat one offer key
// (exchangetest.SharedKeys, whatever the seat's ed25519_key_ref names), so the
// offer is authentic for seat B and the denial is the lookup's own.
func TestTenantCatalog_AnotherTenantsOfferIsContentUnavailable(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	offer := offerOn(t, h, clientAt(h, harnessExchangeDomain), harnessExchangeDomain, c.onlyAURI, rateTenantA)
	offer.Exchange = tenantBDomain()
	sig, err := helpers.SignOffer(h.offerKey, offer)
	if err != nil {
		t.Fatalf("sign the offer for seat B: %v", err)
	}
	offer.Signature = sig
	b := c.viewB()
	before := balanceOf(t, h, b.ref)

	const txID = "tx-tenant-a-resource-on-tenant-b"
	resp, err := executeClaimedAs(t, h, callerVia(h, h.baseTransport, b.host), txID, offer)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_CONTENT_UNAVAILABLE)
	// The idempotency key is global, so one absent row means neither seat
	// stored a transaction.
	assertNoTransaction(t, h, derivedTxKey(txID, offer))
	assertCharged(t, h, b, before, 0)
}

// A relayed purchase and its exact retry are judged by the relay policy of the
// seat that sells the entry. Seat A accepts relayed purchases and seat B does
// not, so if the retry path looked the offer up in seat B's index, the relayed
// purchase on seat A would be refused.
func TestTenantCatalog_RelayedRetryIsJudgedByTheSelectedTenantsEntry(t *testing.T) {
	c := newTwoTenantCatalog(t)
	h := c.h
	h.enableBrokerRelay(t, h.tenantID)
	offer := offerOn(t, h, h.exchangeClient, harnessExchangeDomain, c.sharedURI, rateTenantA)
	relay := h.brokerRelayClient(t, "broker.two-tenants.v1")
	a := c.viewA()
	before := balanceOf(t, h, a.ref)

	const txID = "tx-relayed-on-tenant-a"
	first, err := executeBrokerRelay(t, h, relay, txID, offer)
	if err != nil {
		t.Fatalf("relayed purchase on seat A: %v", err)
	}
	second, err := executeBrokerRelay(t, h, relay, txID, offer)
	if err != nil {
		t.Fatalf("relayed retry on seat A: %v", err)
	}
	if !proto.Equal(first.Msg, second.Msg) {
		t.Fatalf("relayed retry answered\n%v\nwant the stored\n%v", second.Msg, first.Msg)
	}
	rec, err := repo.NewTransactionRepo(h.queries).ByTenantAndIdempotencyKey(h.ctx, a.id, derivedTxKey(txID, offer))
	if err != nil || rec.TenantID != a.id {
		t.Fatalf("relayed purchase stored under seat %q (err %v), want %q", rec.TenantID, err, a.id)
	}
	assertCharged(t, h, a, before, 1)
}
