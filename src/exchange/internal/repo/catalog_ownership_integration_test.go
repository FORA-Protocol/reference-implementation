//go:build integration

package repo_test

import (
	"context"
	"slices"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
)

// TestCatalogOwnersOf_ReadsOnlyTheRowsAPushTouches pins the read the
// URI-ownership gate makes per push: the rows that hold one of the pushed URIs
// or one of the pushed resource ids, from every tenant, and no other row of the
// catalog.
func TestCatalogOwnersOf_ReadsOnlyTheRowsAPushTouches(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	seedTenantRow(t, ctx, pool, "t-own-a", "own-a.example")
	seedTenantRow(t, ctx, pool, "t-own-b", "own-b.example")
	repotest.SeedPublisher(t, ctx, pool, "pub-own", "Owner Press")
	store := func(tenantID, resourceID, uri, domain string) {
		repotest.SeedCatalogRow(t, ctx, pool, repotest.CatalogRow{
			TenantID: tenantID, ResourceID: resourceID, URI: uri, Domain: domain, OwnerID: "pub-own",
		})
	}
	store("t-own-a", "a:by-uri", "https://own-a.example/by-uri", "own-a.example")
	store("t-own-a", "a:by-id", "https://own-a.example/by-id", "own-a.example")
	store("t-own-b", "b:other-tenant", "https://own-b.example/x", "own-b.example")
	store("t-own-a", "a:untouched", "https://own-a.example/untouched", "own-a.example")

	got, err := repo.NewCatalogRepo(sqlc.New(pool)).OwnersOf(ctx,
		[]string{"https://own-a.example/by-uri", "https://own-b.example/x", "https://own-a.example/not-stored"},
		[]string{"a:by-id", "a:not-stored"},
	)
	if err != nil {
		t.Fatalf("OwnersOf: %v", err)
	}
	slices.SortFunc(got, func(x, y repo.CatalogURIOwner) int {
		if x.ResourceID < y.ResourceID {
			return -1
		}
		if x.ResourceID > y.ResourceID {
			return 1
		}
		return 0
	})
	want := []repo.CatalogURIOwner{
		{ResourceID: "a:by-id", URI: "https://own-a.example/by-id"},
		{ResourceID: "a:by-uri", URI: "https://own-a.example/by-uri"},
		{ResourceID: "b:other-tenant", URI: "https://own-b.example/x"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("OwnersOf = %+v, want %+v", got, want)
	}

	none, err := repo.NewCatalogRepo(sqlc.New(pool)).OwnersOf(ctx, nil, nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("OwnersOf(nothing) = %+v, %v; want no rows", none, err)
	}
}
