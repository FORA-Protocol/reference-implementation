//go:build integration

package service_test

import (
	"context"
	"sync/atomic"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

// countingListAll delegates to the real catalog repository and counts the
// full-catalog reads, the cost a push must no longer pay.
type countingListAll struct {
	repo.CatalogRepo
	calls atomic.Int32
}

func (c *countingListAll) ListAll(ctx context.Context) ([]repo.CatalogEntry, error) {
	c.calls.Add(1)
	return c.CatalogRepo.ListAll(ctx)
}

// newPushService arranges the seat and the active site the pushes go to and
// returns a CatalogService over catalog, not yet bootstrapped.
func newPushService(t *testing.T, ctx context.Context, pool *pgxpool.Pool, catalog repo.CatalogRepo) *service.CatalogService {
	t.Helper()
	// The seat's domain is this Exchange's own domain: the push resolves the
	// seat from EXCHANGE_DOMAIN, not from the entry's domain. No public RPC
	// creates a seat, so it is arranged through repo.SeatProvisionRepo, the port
	// a deployment's boot fixture provisions its seats through.
	repotest.SeedSeat(t, ctx, pool, repotest.Seat{ID: "t1", Domain: pushTestExchangeDomain, Ed25519KeyRef: "k"})
	// The site the entries are pushed for, under the payee its manifest
	// attests, listed active on the seat.
	repotest.SeedSite(t, ctx, pool, repotest.Site{
		SeatTenantID: "t1",
		Domain:       pushTestSiteDomain,
		PublisherID:  "owner-" + pushTestSiteDomain,
		NewPublisher: true,
	})
	queries := sqlc.New(pool)
	svc := service.NewCatalogService(service.CatalogDeps{
		Catalog:        catalog,
		Tenants:        repo.NewTenantReadRepo(queries),
		Sites:          repo.NewPublisherDomainReadRepo(queries),
		Listings:       repo.NewPublisherListingReadRepo(queries),
		Registry:       nopRegistry{},
		Manifests:      authorizeAllManifests{},
		TxRunner:       sharedb.PoolRunner{Pool: pool},
		ExchangeDomain: pushTestExchangeDomain,
	})
	return svc
}

func bootstrapped(t *testing.T, ctx context.Context, svc *service.CatalogService) *service.CatalogService {
	t.Helper()
	if err := svc.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	return svc
}

func push(ctx context.Context, svc *service.CatalogService, entries ...*forav1.ResourceEntry) error {
	_, err := svc.PushResources(ctx, &forav1.PushResourcesRequest{
		Exchange: pushTestExchangeDomain,
		Ver:      helpers.ProtocolVersion,
		TenantId: "t1",
		CallerId: pushTestSiteDomain,
		Entries:  entries,
	}, service.PushSourceOther)
	return err
}

func page(path, title string) *forav1.ResourceEntry {
	return &forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: path, Title: &title}
}

// TestPushResources_ReadsTheWholeCatalogOnlyAtBootstrap counts the calls to the
// catalog repository's ListAll, the full read a push used to pay twice: once for
// the URI-ownership gate and once to rebuild the snapshot. Bootstrap makes the
// one call; a first push and a re-push of the same pages make none. It calls the
// service directly because the count is visible only at the repository port;
// what a push publishes, and in which order, is tested through the
// PushResources and DiscoverResources RPCs in the transport package.
func TestPushResources_ReadsTheWholeCatalogOnlyAtBootstrap(t *testing.T) {
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)
	catalog := &countingListAll{CatalogRepo: repo.NewCatalogRepo(sqlc.New(pool))}
	svc := bootstrapped(t, ctx, newPushService(t, ctx, pool, catalog))
	if got := catalog.calls.Load(); got != 1 {
		t.Fatalf("Bootstrap called ListAll %d times, want once", got)
	}

	if err := push(ctx, svc, page("/a", "first"), page("/b", "first")); err != nil {
		t.Fatalf("first push: %v", err)
	}
	if err := push(ctx, svc, page("/a", "second")); err != nil {
		t.Fatalf("re-push: %v", err)
	}
	if got := catalog.calls.Load(); got != 1 {
		t.Fatalf("pushes called ListAll %d more times, want none", got-1)
	}
}
