//go:build integration

package service_test

import (
	"context"
	"sync/atomic"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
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

func bootstrapped(t *testing.T, ctx context.Context, svc *service.CatalogService) *service.CatalogService {
	t.Helper()
	if err := svc.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	return svc
}

func push(ctx context.Context, svc *service.CatalogService, entries ...*forav1.ResourceEntry) error {
	_, err := svc.PushResources(ctx, pushRequest(pushTestSiteDomain, entries...), service.PushSourceOther)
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
	svc, ctx := newPushService(t, ctx, pool, catalog, pushTestSiteDomain)
	bootstrapped(t, ctx, svc)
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
