//go:build integration

package transport_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgxpool"
	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// A pending or suspended seat refuses new business with failed_precondition and
// its own error kind, and still serves its manifest, its key directory and its
// old business. The harness rereads the seat map before every request, so a
// state change is seen by the next request. Every leg goes through the public
// RPCs, the console routes and the documents; the state change itself is
// arranged through the production provisioning repository, because no public
// route changes a seat's state yet (the operator's setup command will).

const (
	kindTenantNotActive = "tenant_not_active"
	kindTenantSuspended = "tenant_suspended"
	keyDirectoryPath    = "/.well-known/http-message-signatures-directory"
	// pushedWhileSuspended is the path of the catalog push a suspended seat
	// refuses.
	pushedWhileSuspended = "/articles/pushed-while-suspended"
)

// setTenantStatus moves the seat to status through the production provisioning
// repository. No public route changes a seat's state yet.
func setTenantStatus(t *testing.T, h *testHarness, status repo.TenantStatus) {
	t.Helper()
	setTenantStatusOf(t, h.pool, h.tenantID, status)
}

// setTenantStatusOf is setTenantStatus for a seat of any fixture's database.
func setTenantStatusOf(t *testing.T, pool *pgxpool.Pool, tenantID string, status repo.TenantStatus) {
	t.Helper()
	ctx := context.Background()
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := repo.NewSeatProvisionRepo().SetTenantStatus(ctx, tx, tenantID, status, "lifecycle test")
		return err
	})
	if err != nil {
		t.Fatalf("set the seat to %s: %v", status, err)
	}
}

// assertTenantRefusal checks that err is failed_precondition carrying kind, and
// that its message names neither the seat's hostname nor its tenant id.
func assertTenantRefusal(t *testing.T, h *testHarness, err error, kind string) {
	t.Helper()
	assertConnectCode(t, err, connect.CodeFailedPrecondition)
	var ce *connect.Error
	if !errors.As(err, &ce) {
		t.Fatalf("not a connect error: %v", err)
	}
	msg := ce.Message()
	if !strings.Contains(msg, kind) {
		t.Fatalf("refusal %q does not carry the kind %q", msg, kind)
	}
	if strings.Contains(msg, harnessExchangeDomain) || strings.Contains(msg, h.tenantID) {
		t.Fatalf("refusal %q names the seat", msg)
	}
}

// assertDocumentsServed checks that the seat's manifest and key directory
// answer 200.
func assertDocumentsServed(t *testing.T, h *testHarness) {
	t.Helper()
	for _, path := range []string{"/.well-known/fora.json", keyDirectoryPath} {
		if status := getDocument(t, h, harnessExchangeDomain, path); status != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, status)
		}
	}
}

// discoverRaw asks the harness seat about uri and returns the answer as is.
func discoverRaw(h *testHarness, uri string) (*connect.Response[forav1.ResourceResponse], error) {
	return h.exchangeClient.DiscoverResources(h.ctx, connect.NewRequest(
		newResourceQuery(newRequester("agent-test", "agent.example"), []string{uri})))
}

func TestTenantLifecycle_PendingTenantServesDocumentsRefusesNewBusinessUntilActive(t *testing.T) {
	h := newTestHarness(t)
	uri := seededResource(t, h)
	newcomer := h.addUnregisteredCaller(t, "agent-newcomer")

	setTenantStatus(t, h, repo.TenantStatusPending)
	assertDocumentsServed(t, h)
	_, err := discoverRaw(h, uri)
	assertTenantRefusal(t, h, err, kindTenantNotActive)
	_, err = newcomer.client.Register(h.ctx, connect.NewRequest(newRegisterRequest(nil)))
	assertTenantRefusal(t, h, err, kindTenantNotActive)
	_, err = newcomer.client.GetAccountStatus(h.ctx, connect.NewRequest(newAccountStatusRequest()))
	assertConnectCode(t, err, connect.CodeNotFound)

	setTenantStatus(t, h, repo.TenantStatusActive)
	if offers := discoverURI(t, h, uri); len(offers) == 0 {
		t.Fatal("discovery found no offer after the seat became active")
	}
	registerCaller(t, h.ctx, newcomer.client)
}

// suspendedTenant is the business a seat has outstanding when it is suspended:
// a seller, a purchase completed under a known key, an offer issued and not
// bought, and an agent that has not registered.
type suspendedTenant struct {
	p         *publisherConsole
	s         seller
	bought    *forav1.Offer
	completed *forav1.TransactionResultItem
	unused    *forav1.Offer
	newcomer  executeCaller
}

func TestTenantLifecycle_SuspendedTenantRefusesNewBusinessServesOldBusinessAndResumes(t *testing.T) {
	p := startPublisherConsole(t, 0)
	s := p.newSeller(t, "suspended")
	bought := p.offerFor(t, s, "/articles/bought", seedPricedTerm())
	first, err := executeOfferRawWithID(t, p.h, bought, "tx-before")
	if err != nil {
		t.Fatalf("purchase before the suspension: %v", err)
	}
	tenant := suspendedTenant{
		p: p, s: s, bought: bought,
		completed: exchangetest.Delivered(t, first.Msg, s.domain+"/articles/bought"),
		unused:    p.offerFor(t, s, "/articles/unused", seedPricedTerm()),
		newcomer:  p.h.addUnregisteredCaller(t, "agent-newcomer"),
	}

	setTenantStatus(t, p.h, repo.TenantStatusSuspended)
	assertDocumentsServed(t, p.h)
	assertSuspendedRefusesAgentBusiness(t, tenant)
	assertSuspendedRefusesConsoleWrite(t, tenant)
	assertSuspendedServesOldBusiness(t, tenant)

	// Set back to active, the seat takes new business again.
	setTenantStatus(t, p.h, repo.TenantStatusActive)
	// The push refused while suspended stored nothing: the active seat's
	// catalog has no entry for it.
	pushed, err := discoverRaw(p.h, "https://"+s.domain+pushedWhileSuspended)
	if err != nil {
		t.Fatalf("discover the refused push after the seat is active again: %v", err)
	}
	if len(pushed.Msg.GetOfferGroups()[0].GetOffers()) != 0 {
		t.Fatal("a catalog push refused while the seat was suspended was stored")
	}
	registerCaller(t, p.h.ctx, tenant.newcomer.client)
	again, err := executeOfferRawWithID(t, p.h, tenant.unused, "tx-new")
	if err != nil {
		t.Fatalf("a new purchase after the seat is active again: %v", err)
	}
	if singleResultItem(t, again).GetRetrievalEndpoint() == "" {
		t.Fatal("a new purchase after the seat is active again was denied")
	}
}

// assertSuspendedRefusesAgentBusiness: registration, discovery, a catalog push
// and the purchase of an offer issued before the suspension are each refused
// with the suspended kind, and none leaves anything behind.
func assertSuspendedRefusesAgentBusiness(t *testing.T, tenant suspendedTenant) {
	t.Helper()
	h := tenant.p.h
	_, err := tenant.newcomer.client.Register(h.ctx, connect.NewRequest(newRegisterRequest(nil)))
	assertTenantRefusal(t, h, err, kindTenantSuspended)
	_, err = tenant.newcomer.client.GetAccountStatus(h.ctx, connect.NewRequest(newAccountStatusRequest()))
	assertConnectCode(t, err, connect.CodeNotFound)

	_, err = discoverRaw(h, "https://"+tenant.s.domain+"/articles/unused")
	assertTenantRefusal(t, h, err, kindTenantSuspended)

	_, err = h.catalogClient.PushResources(h.ctx, connect.NewRequest(
		newPushRequest(h.tenantID, "agent-test", []*forav1.ResourceEntry{{
			Domain: tenant.s.domain, Path: pushedWhileSuspended,
			Terms: []*forav1.LicenseTerm{seedPricedTerm()},
		}})))
	assertTenantRefusal(t, h, err, kindTenantSuspended)

	_, err = executeOfferRawWithID(t, h, tenant.unused, "tx-new")
	assertTenantRefusal(t, h, err, kindTenantSuspended)
	assertNoTransaction(t, h, derivedTxKey("tx-new", tenant.unused))
}

// assertSuspendedRefusesConsoleWrite: saving a new site is refused in the
// console's error shape with the suspended kind, and the seller still holds
// only its one site.
func assertSuspendedRefusesConsoleWrite(t *testing.T, tenant suspendedTenant) {
	t.Helper()
	f := tenant.p.consoleFixture
	req := siteBody(tenant.s.actor, tenant.s.publisherID, "second-suspended.example")
	req["cdn"] = "cloudflare"
	status, body := f.post(t, consolePath(transport.ConsoleRegisterDomainPath), req)
	if status != http.StatusBadRequest || body["kind"] != kindTenantSuspended {
		t.Fatalf("RegisterDomain on a suspended seat: status = %d, body = %v; want 400 %s",
			status, body, kindTenantSuspended)
	}
	if msg, _ := body["error"].(string); strings.Contains(msg, harnessExchangeDomain) {
		t.Fatalf("console refusal %q names the seat", msg)
	}
	if _, sites := listRegistrations(t, f, tenant.s.actor); len(sites) != 1 {
		t.Fatalf("the seller holds %d sites after a refused save, want 1: %v", len(sites), sites)
	}
}

// assertSuspendedServesOldBusiness: the retry of the completed purchase returns
// its stored result, paid URL included; a usage report for it is accepted; and
// the console's history read lists it.
//
// The paid URL is delivered by the edge, which asks the Exchange for nothing
// but the key directory, and assertDocumentsServed has checked that it is
// served. No refund route exists yet, so there is no refund to drive here.
func assertSuspendedServesOldBusiness(t *testing.T, tenant suspendedTenant) {
	t.Helper()
	p := tenant.p
	retry, err := executeOfferRawWithID(t, p.h, tenant.bought, "tx-before")
	if err != nil {
		t.Fatalf("the retry of a completed purchase: %v", err)
	}
	got := singleResultItem(t, retry)
	if got.GetTransactionId() != tenant.completed.GetTransactionId() ||
		got.GetRetrievalEndpoint() != tenant.completed.GetRetrievalEndpoint() {
		t.Fatalf("the retry answered %q at %q, want the stored %q at %q",
			got.GetTransactionId(), got.GetRetrievalEndpoint(),
			tenant.completed.GetTransactionId(), tenant.completed.GetRetrievalEndpoint())
	}
	if err := p.report(t, tenant.completed, 1); err != nil {
		t.Fatalf("a usage report on a suspended seat: %v", err)
	}
	rows := rowsOf(t, p.transactionsPage(t, tenant.s, "", 0, ""), "transactions")
	if len(rows) != 1 || field(t, rows[0], "transaction_id") != tenant.completed.GetTransactionId() {
		t.Fatalf("the history read lists %v, want the one completed purchase", rows)
	}
}

// On a suspended seat the exact retry of a purchase made under a claim returns
// its stored result, and the same key with another offer is refused as reuse,
// exactly as when the seat is active. It is never handed the first purchase's
// result and URL, and it records nothing.
func TestTenantLifecycle_ASuspendedTenantServesTheClaimedRetryAndRefusesTheKeyWithOtherItems(t *testing.T) {
	h := newTestHarness(t)
	caller := h.defaultCaller()
	bought := pushDiscoverTermOffer(t, h, "/articles/claimed", seedPricedTerm())
	other := pushDiscoverTermOffer(t, h, "/articles/other", seedPricedTerm())
	first, err := executeClaimedAs(t, h, caller, "tx-claimed", bought)
	if err != nil {
		t.Fatalf("purchase before the suspension: %v", err)
	}
	completed := singleResultItem(t, first)

	setTenantStatus(t, h, repo.TenantStatusSuspended)
	retry, err := executeClaimedAs(t, h, caller, "tx-claimed", bought)
	if err != nil {
		t.Fatalf("the exact retry on a suspended seat: %v", err)
	}
	if got := singleResultItem(t, retry); got.GetTransactionId() != completed.GetTransactionId() {
		t.Fatalf("the retry answered transaction %q, want the stored %q",
			got.GetTransactionId(), completed.GetTransactionId())
	}
	reused, err := executeClaimedAs(t, h, caller, "tx-claimed", other)
	assertConnectCode(t, err, connect.CodeAlreadyExists)
	if reused != nil {
		t.Fatalf("the key reused with another offer was answered: %v", reused.Msg)
	}
	assertNoTransaction(t, h, derivedTxKey("tx-claimed", other))
}
