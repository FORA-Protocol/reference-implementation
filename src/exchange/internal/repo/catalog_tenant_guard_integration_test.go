//go:build integration

package repo_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
)

// TestCatalogUpsert_RowOfAnotherTenantRefused pins the DATABASE backstop that
// keeps a catalog row on its tenant: the upsert never rewrites tenant_id, and
// its DO UPDATE is suppressed when the existing row belongs to another tenant.
// No RPC can drive this path. A public push derives every resource_id as
// <tenant_id>::<content_id> from the tenant its Host selected, so a push never
// names another tenant's resource_id and never reaches this guard. That is why
// this test stays at the repository tier: it arranges and asserts through the
// production CatalogRepo surface, and proves the write itself refuses to take
// over another tenant's row.
//
// The tenants are arranged through repo.SeatProvisionRepo, the port a
// deployment's boot fixture provisions its tenants through.
func TestCatalogUpsert_RowOfAnotherTenantRefused(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	catalog := repo.NewCatalogRepo(sqlc.New(pool))
	const (
		tenantA = "t-guard-a"
		tenantB = "t-guard-b"
		ownerID = "pub-tenant-guard"
	)
	seedTenantRow(t, ctx, pool, tenantA, "exchange-a.example")
	seedTenantRow(t, ctx, pool, tenantB, "exchange-b.example")
	repotest.SeedPublisher(t, ctx, pool, ownerID, "Stoa Press")

	entry := repo.CatalogEntry{
		ResourceID:      tenantA + "::article",
		TenantID:        tenantA,
		URI:             "https://publisher.example/articles/one",
		URIPrefix:       "https://publisher.example/articles/one",
		Domain:          "publisher.example",
		PricingJSON:     []byte(`{}`),
		DeliveryMethod:  "INSTRUCTIONS",
		ResourceOwnerID: ownerID,
	}
	if _, err := catalog.Upsert(ctx, entry); err != nil {
		t.Fatalf("upsert for tenant A: %v", err)
	}

	// The same resource_id and URI, written for tenant B. Without the guard,
	// the update would set tenant_id to B and hand A's row to B.
	takeover := entry
	takeover.TenantID = tenantB
	title := "taken over"
	takeover.Title = &title
	if _, err := catalog.Upsert(ctx, takeover); !errors.Is(err, repo.ErrCatalogRowOfAnotherTenant) {
		t.Fatalf("Upsert of tenant A's resource_id for tenant B = %v, want repo.ErrCatalogRowOfAnotherTenant", err)
	}
	// The transactional path reads the cause inside the same transaction and
	// refuses the same way.
	txErr := db.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := catalog.UpsertTx(ctx, tx, takeover)
		return err
	})
	if !errors.Is(txErr, repo.ErrCatalogRowOfAnotherTenant) {
		t.Fatalf("UpsertTx of tenant A's resource_id for tenant B = %v, want repo.ErrCatalogRowOfAnotherTenant", txErr)
	}

	assertRowUnchanged(t, ctx, catalog, entry)
	// Tenant B has no row: ByID and ListByTenant read only the named tenant's rows.
	if _, err := catalog.ByID(ctx, tenantB, entry.ResourceID); !errors.Is(err, repo.ErrCatalogNotFound) {
		t.Errorf("ByID(tenant B, A's resource_id) = %v, want repo.ErrCatalogNotFound", err)
	}
	if rows, err := catalog.ListByTenant(ctx, tenantB); err != nil || len(rows) != 0 {
		t.Errorf("ListByTenant(tenant B) = %d rows, err %v; want 0 rows", len(rows), err)
	}
	rows, err := catalog.ListByTenant(ctx, tenantA)
	if err != nil || len(rows) != 1 || rows[0].ResourceID != entry.ResourceID {
		t.Errorf("ListByTenant(tenant A) = %+v, err %v; want tenant A's one row", rows, err)
	}
}

// assertRowUnchanged reads the row back on its own tenant and checks that the
// refused writes changed neither its tenant nor its fields.
func assertRowUnchanged(t *testing.T, ctx context.Context, catalog repo.CatalogRepo, want repo.CatalogEntry) {
	t.Helper()
	got, err := catalog.ByID(ctx, want.TenantID, want.ResourceID)
	if err != nil {
		t.Fatalf("ByID(tenant A) after the refused upserts: %v", err)
	}
	if got.TenantID != want.TenantID || got.URI != want.URI || got.Title != nil {
		t.Errorf("row after the refused upserts = tenant %q, uri %q, title %v; want tenant %q, uri %q, no title",
			got.TenantID, got.URI, got.Title, want.TenantID, want.URI)
	}
}
