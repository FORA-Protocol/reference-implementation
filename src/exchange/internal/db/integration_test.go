//go:build integration

package db_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// TestExchangeMigrationsSmoke round-trips a tenant through the sqlc layer on
// the migrated-to-head schema (TestMain applies the migrations once for the
// whole package; a migration failure fails the suite before any test runs).
func TestExchangeMigrationsSmoke(t *testing.T) {
	ctx := context.Background()
	pool := sharedb.AcquireTestDB(t, ctx, sharedPG)

	q := sqlc.New(pool)
	tenantID := "t_" + uuid.NewString()

	tenant, err := q.InsertTenant(ctx, sqlc.InsertTenantParams{
		TenantID:        tenantID,
		Domain:          tenantID + ".example",
		Ed25519KeyRef:   "secret://ed25519/" + tenantID,
		ReportingPolicy: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("InsertTenant: %v", err)
	}
	if tenant.TenantID != tenantID {
		t.Errorf("tenant_id roundtrip: got %q want %q", tenant.TenantID, tenantID)
	}
	if !tenant.LedgerNamespace.Valid || tenant.LedgerNamespace.String != tenantID+":" {
		t.Errorf("ledger_namespace: got %+v want %q", tenant.LedgerNamespace, tenantID+":")
	}
	_, err = q.InsertTenant(ctx, sqlc.InsertTenantParams{
		TenantID:        "t:colon",
		Domain:          "colon.example",
		Ed25519KeyRef:   "secret://ed25519/colon",
		ReportingPolicy: []byte(`{}`),
	})
	requireViolation(t, err, "23514", "InsertTenant with a colon in the tenant id")

	got, err := q.GetTenantByDomain(ctx, tenant.Domain)
	if err != nil {
		t.Fatalf("GetTenantByDomain: %v", err)
	}
	if got.TenantID != tenantID {
		t.Errorf("round-trip tenant_id: got %q want %q", got.TenantID, tenantID)
	}
}
