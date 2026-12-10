//go:build integration

package transport_test

import (
	"context"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	exchangedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// The seat map is reread every 30 s. A failed reread keeps the last map; once
// the last good read is more than 60 s old, new business is refused and old
// business still proceeds, because a seat may have been suspended since.
//
// The failure is a real one: the map reads its seats from a second Postgres
// that the test stops, while everything else runs on the harness database. The
// map's clock is the test's, so 60 s pass without waiting. Every leg goes
// through the public RPCs.

// switchedLister reads the seats from whichever repository the test points it
// at. Both are the production repository over a real database.
type switchedLister struct {
	mu  sync.Mutex
	cur tenantmap.Lister
}

func (s *switchedLister) ListAll(ctx context.Context) ([]repo.Tenant, error) {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	return cur.ListAll(ctx)
}

func (s *switchedLister) use(l tenantmap.Lister) {
	s.mu.Lock()
	s.cur = l
	s.mu.Unlock()
}

// staleRig is the harness with a seat map read from a second database.
type staleRig struct {
	h          *testHarness
	clk        *clock.DeterministicClock
	tenants    *tenantmap.Map
	lister     *switchedLister
	stopTenant func()
}

// newStaleRig copies the harness seats into a second database, reads the seat
// map from there, and serves the harness over that map.
func newStaleRig(t *testing.T) *staleRig {
	t.Helper()
	r := &staleRig{clk: clock.NewDeterministic(time.Now().UTC()), lister: &switchedLister{}}
	r.h = newTestHarnessWith(t, harnessOptions{
		tenants: func(t *testing.T, pool *pgxpool.Pool) *tenantmap.Map {
			t.Helper()
			ctx := context.Background()
			dsn, stop := sharedb.StartPostgresWithStop(t, ctx)
			if err := sharedb.Migrate(exchangedb.Migrations, exchangedb.MigrationsDir, dsn,
				exchangedb.MigrationsTable, testutil.DiscardLogger()); err != nil {
				t.Fatalf("migrate the seat database: %v", err)
			}
			tenantPool := sharedb.OpenForTest(t, ctx, dsn)
			copyTenants(t, ctx, pool, tenantPool)
			r.stopTenant = stop
			r.lister.use(repo.NewTenantListRepo(sqlc.New(tenantPool)))
			r.tenants = tenantmap.New(r.lister, r.clk, testutil.DiscardLogger())
			if err := r.tenants.Load(ctx); err != nil {
				t.Fatalf("load seats: %v", err)
			}
			return r.tenants
		},
	})
	return r
}

// copyTenants creates every seat of from in to, through the provisioning port.
func copyTenants(t *testing.T, ctx context.Context, from, to *pgxpool.Pool) {
	t.Helper()
	tenants, err := repo.NewTenantListRepo(sqlc.New(from)).ListAll(ctx)
	if err != nil {
		t.Fatalf("list seats: %v", err)
	}
	for _, s := range tenants {
		err := sharedb.WithTx(ctx, to, func(tx pgx.Tx) error {
			_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(ctx, tx, repo.NewSeat{
				TenantID: s.ID, Domain: s.Domain, Ed25519KeyRef: s.Ed25519KeyRef, RSAKeyRef: s.RSAKeyRef,
				ActivateNewAgentsByDefault: s.ActivateNewAgentsByDefault, Status: s.Status,
			})
			return err
		})
		if err != nil {
			t.Fatalf("copy seat %s: %v", s.ID, err)
		}
	}
}

func TestStaleTenantMap_RefusesNewBusinessServesOldBusinessAndRecovers(t *testing.T) {
	r := newStaleRig(t)
	h := r.h

	// Before the fault: one completed purchase, and one offer issued but not
	// bought yet.
	bought := pushDiscoverTermOffer(t, h, "/articles/bought", seedPricedTerm())
	first, err := executeOfferRawWithID(t, h, bought, "tx-before")
	if err != nil {
		t.Fatalf("purchase before the fault: %v", err)
	}
	completed := singleResultItem(t, first)
	unused := pushDiscoverTermOffer(t, h, "/articles/unused", seedPricedTerm())
	newcomer := h.addUnregisteredCaller(t, "agent-newcomer")

	// The seat database goes away; the reread fails and the last map stays.
	r.stopTenant()
	if err := r.tenants.Load(h.ctx); err == nil {
		t.Fatal("a reread from a stopped database succeeded")
	}
	r.clk.Advance(tenantmap.MaxAge - time.Second)
	if offers := discoverURI(t, h, "https://"+h.siteDomain+"/articles/unused"); len(offers) == 0 {
		t.Fatal("within 60 s of the last good read, discovery stopped")
	}

	// More than 60 s since the last good read.
	r.clk.Advance(2 * time.Second)
	assertStaleRefusesNewBusiness(t, h, newcomer, unused)
	assertStaleServesOldBusiness(t, h, bought, completed)

	// A reread succeeds again, from the harness database, and new business is
	// accepted again.
	r.lister.use(repo.NewTenantListRepo(h.queries))
	if err := r.tenants.Load(h.ctx); err != nil {
		t.Fatalf("reread after the database is back: %v", err)
	}
	registerCaller(t, h.ctx, newcomer.client)
	again, err := executeOfferRawWithID(t, h, unused, "tx-new")
	if err != nil {
		t.Fatalf("a new purchase after recovery: %v", err)
	}
	if singleResultItem(t, again).GetRetrievalEndpoint() == "" {
		t.Fatal("a new purchase after recovery was denied")
	}
}

// assertStaleRefusesNewBusiness: a registration and a purchase under a new
// idempotency key, of an offer issued before the fault, are refused
// unavailable, and neither leaves anything behind.
func assertStaleRefusesNewBusiness(t *testing.T, h *testHarness, newcomer executeCaller, unused *forav1.Offer) {
	t.Helper()
	_, err := newcomer.client.Register(h.ctx, connect.NewRequest(newRegisterRequest(nil)))
	assertConnectCode(t, err, connect.CodeUnavailable)
	_, err = newcomer.client.GetAccountStatus(h.ctx, connect.NewRequest(newAccountStatusRequest()))
	assertConnectCode(t, err, connect.CodeNotFound)

	_, err = executeOfferRawWithID(t, h, unused, "tx-new")
	assertConnectCode(t, err, connect.CodeUnavailable)
	assertNoTransaction(t, h, "tx-new:"+unused.GetOfferId())
}

// assertStaleServesOldBusiness: the retry of the completed purchase returns its
// stored result, and a usage report for it is accepted.
func assertStaleServesOldBusiness(
	t *testing.T, h *testHarness, bought *forav1.Offer, completed *forav1.TransactionResultItem,
) {
	t.Helper()
	retry, err := executeOfferRawWithID(t, h, bought, "tx-before")
	if err != nil {
		t.Fatalf("the retry of a completed purchase: %v", err)
	}
	if got := singleResultItem(t, retry); got.GetTransactionId() != completed.GetTransactionId() {
		t.Fatalf("the retry answered transaction %q, want the stored %q",
			got.GetTransactionId(), completed.GetTransactionId())
	}
	reportFor(t, h, "r-stale", completed, 1)
}
