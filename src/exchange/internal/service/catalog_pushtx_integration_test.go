//go:build integration

package service_test

import (
	"context"
	"errors"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

// failOnNthUpsertTx delegates real in-tx upserts but fails the nth call, so a
// prior committed-within-tx insert exists for the rollback to undo.
type failOnNthUpsertTx struct {
	repo.CatalogRepo
	failAt int
	calls  int
}

func (f *failOnNthUpsertTx) UpsertTx(
	ctx context.Context, tx pgx.Tx, e repo.CatalogEntry,
) (repo.CatalogEntry, error) {
	f.calls++
	if f.calls >= f.failAt {
		return repo.CatalogEntry{}, errors.New("injected upsert failure")
	}
	return f.CatalogRepo.UpsertTx(ctx, tx, e)
}

// TestPushResources_AtomicRollbackOnMidBatchFailure proves the accepted-entries
// upsert batch is transactional (Arch rule 7): when the second entry's upsert
// fails, the first entry's insert is rolled back and the catalog stays empty.
func TestPushResources_AtomicRollbackOnMidBatchFailure(t *testing.T) {
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)

	realRepo := repo.NewCatalogRepo(sqlc.New(pool))
	failing := &failOnNthUpsertTx{CatalogRepo: realRepo, failAt: 2}
	svc, ctx := newPushService(t, ctx, pool, failing, pushTestSiteDomain)

	_, err := svc.PushResources(ctx, pushRequest(pushTestSiteDomain,
		&forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: "/a"},
		&forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: "/b"},
	), service.PushSourceOther)
	if err == nil {
		t.Fatal("expected PushResources to fail on the injected mid-batch error")
	}

	all, err := realRepo.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("expected 0 catalog rows after rollback, got %d", len(all))
	}
}
