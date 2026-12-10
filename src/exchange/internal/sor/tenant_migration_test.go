//go:build integration

package sor_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
	sordb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor/db"
)

// SoR migration 000002 gives every account a seat. Accounts written before it
// have no seat until the Exchange's one-time step assigns them, through
// PostgresAdapter.AssignUnownedAccounts. Such older rows have no write path at
// head, so these tests seed them with direct statements at version 1, the
// schema they were written under, as the Exchange's own migration tests do.

const sorTenantVersion = 2

var sorSchemaProbe = sharedb.SchemaProbe{
	Schema:     "sor",
	Migrations: sordb.Migrations,
	Dir:        sordb.MigrationsDir,
	Table:      sordb.MigrationsTable,
}

// seedLegacyAccounts migrates down to version 1, inserts accounts without a
// seat (one active, one not), and migrates back to head.
func seedLegacyAccounts(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	m := sorSchemaProbe.Migrator(t, dsn)
	if err := m.Migrate(sorTenantVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d: %v", sorTenantVersion-1, err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		INSERT INTO sor.agent_accounts (billing_ref, subdomain, active, legal_entity, extra)
		VALUES ('ref-old-1', 'old1.agents.example', true, 'Old One Ltd', '{"vat_id":"GB1"}'),
		       ('ref-old-2', 'old2.agents.example', false, NULL, '{}')`); err != nil {
		t.Fatalf("seed accounts at version 1: %v", err)
	}
	if err := m.Migrate(sorTenantVersion); err != nil {
		t.Fatalf("migrate up to version %d with older accounts: %v", sorTenantVersion, err)
	}
	return pool, dsn
}

func TestSoRTenantMigration_OlderAccountsKeepNoTenantAndThePairIsEnforced(t *testing.T) {
	ctx := context.Background()
	pool, dsn := seedLegacyAccounts(t, ctx)

	if !sorSchemaProbe.Exists(t, ctx, dsn,
		`SELECT count(*) = 2 FROM sor.agent_accounts WHERE tenant_id IS NULL`) {
		t.Error("the accounts written before 000002 do not both have a NULL tenant")
	}
	// UNIQUE (subdomain) is gone: the same subdomain on two seats is two rows.
	adapter := sor.NewPostgresAdapter(sharedb.PoolRunner{Pool: pool})
	for _, tenant := range []string{tenantA, tenantB} {
		if _, err := adapter.OnRegister(ctx, sor.OnRegisterRequest{
			TenantID: tenant, BillingRef: "ref-" + tenant, Subdomain: "old1.agents.example", Active: true,
		}); err != nil {
			t.Fatalf("register old1 on %s: %v", tenant, err)
		}
	}
	// The pair is enforced, also for the older rows that have no seat yet.
	for _, stmt := range []string{
		`INSERT INTO sor.agent_accounts (tenant_id, billing_ref, subdomain, active)
		 VALUES ('t_seat_a', 'ref-dup', 'old1.agents.example', true)`,
		`INSERT INTO sor.agent_accounts (billing_ref, subdomain, active)
		 VALUES ('ref-dup', 'old1.agents.example', true)`,
	} {
		_, err := pool.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			t.Errorf("duplicate (tenant, subdomain) = %v, want a unique violation (23505)", err)
		}
	}
}

func TestSoRTenantMigration_AssignUnownedAccountsAssignsOnlyUnownedRowsOnce(t *testing.T) {
	ctx := context.Background()
	pool, dsn := seedLegacyAccounts(t, ctx)
	adapter := sor.NewPostgresAdapter(sharedb.PoolRunner{Pool: pool})
	if _, err := adapter.OnRegister(ctx, sor.OnRegisterRequest{
		TenantID: tenantB, BillingRef: "ref-owned", Subdomain: "new.agents.example", Active: true,
	}); err != nil {
		t.Fatalf("register an account on seat B: %v", err)
	}

	if _, err := adapter.AssignUnownedAccounts(ctx, ""); !errors.Is(err, sor.ErrTenantRequired) {
		t.Fatalf("AssignUnownedAccounts(\"\") = %v, want ErrTenantRequired", err)
	}
	n, err := adapter.AssignUnownedAccounts(ctx, tenantA)
	if err != nil || n != 2 {
		t.Fatalf("AssignUnownedAccounts = (%d, %v), want (2, nil)", n, err)
	}
	n, err = adapter.AssignUnownedAccounts(ctx, tenantA)
	if err != nil || n != 0 {
		t.Fatalf("repeat AssignUnownedAccounts = (%d, %v), want (0, nil)", n, err)
	}
	if !sorSchemaProbe.Exists(t, ctx, dsn, `
		SELECT count(*) = 2 FROM sor.agent_accounts WHERE tenant_id = 't_seat_a'
		   AND ((billing_ref = 'ref-old-1' AND active AND legal_entity = 'Old One Ltd' AND extra = '{"vat_id":"GB1"}')
		     OR (billing_ref = 'ref-old-2' AND NOT active AND legal_entity IS NULL AND extra = '{}'))`) {
		t.Error("the older accounts are not on seat A with their flags and details unchanged")
	}
	if !sorSchemaProbe.Exists(t, ctx, dsn,
		`SELECT EXISTS (SELECT 1 FROM sor.agent_accounts WHERE billing_ref = 'ref-owned' AND tenant_id = 't_seat_b')`) {
		t.Error("the account that already had a seat was moved")
	}
	// The assigned accounts now answer as seat A's: a repeat registration on
	// seat A returns the stored reference.
	acct, err := adapter.OnRegister(ctx, sor.OnRegisterRequest{
		TenantID: tenantA, BillingRef: "ref-new-candidate", Subdomain: "old1.agents.example", Active: false,
	})
	if err != nil || acct.BillingRef != "ref-old-1" {
		t.Fatalf("repeat register on seat A = (%q, %v), want the stored ref-old-1", acct.BillingRef, err)
	}
}

// Down restores UNIQUE (subdomain) while one seat serves, and up applies again.
func TestSoRTenantMigration_DownRestoresTheSubdomainIndex(t *testing.T) {
	ctx := context.Background()
	pool, dsn := seedLegacyAccounts(t, ctx)
	m := sorSchemaProbe.Migrator(t, dsn)
	if err := m.Migrate(sorTenantVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d: %v", sorTenantVersion-1, err)
	}
	if sorSchemaProbe.HasColumn(t, ctx, dsn, "agent_accounts", "tenant_id") {
		t.Error("after down 000002: sor.agent_accounts still has tenant_id")
	}
	_, err := pool.Exec(ctx, `INSERT INTO sor.agent_accounts (billing_ref, subdomain, active)
		VALUES ('ref-dup', 'old1.agents.example', true)`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Errorf("after down 000002: a duplicate subdomain = %v, want a unique violation (23505)", err)
	}
	if err := m.Migrate(sorTenantVersion); err != nil {
		t.Fatalf("migrate up to version %d again: %v", sorTenantVersion, err)
	}
}
