//go:build integration

package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
)

// Migration 000053 gives every seat a lifecycle state, a console hostname and
// its own terms and welcome-credit settings, and makes a seat row impossible to
// delete. A seat's row is never deleted by any product surface, so the refusal
// is a property of the schema, and this file proves it at the schema level: a
// direct statement against the migrated database, as the other migration tests
// in this package do. Rows are seeded through raw SQL for the reason those tests
// give: no repository port deletes a tenant, and the older schemas the down
// steps reach cannot run the head-generated queries.

// tenantStateVersion is the migration under test; the version below it is the
// schema before it.
const tenantStateVersion = 53

// tenantStateColumns are the columns 000053 adds to fora.tenants.
var tenantStateColumns = []string{
	"status", "status_reason", "status_changed_at", "console_hostname",
	"terms_uri", "terms_digest", "default_agent_credits",
}

func tenantStatePool(t *testing.T, ctx context.Context, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func insertTenantRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		INSERT INTO fora.tenants (tenant_id, domain, ed25519_key_ref, reporting_policy)
		VALUES ($1, $1 || '.exchange.example', 'secret://ed25519/' || $1, '{}'::jsonb)`, id); err != nil {
		t.Fatalf("insert seat row %q: %v", id, err)
	}
}

// requireRefused asserts err is the delete trigger's refusal of op.
func requireRefused(t *testing.T, err error, op string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != raiseExceptionSQLState {
		t.Fatalf("%s of fora.tenants = %v, want SQLSTATE %s from the delete trigger", op, err, raiseExceptionSQLState)
	}
	if want := "fora.tenants rows are never deleted: " + op + " is prohibited"; pgErr.Message != want {
		t.Fatalf("%s refused with %q, want %q", op, pgErr.Message, want)
	}
}

func TestTenantStateMigration_RefusesEveryDeleteOfATenant(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	insertTenantRow(t, ctx, pool, "t_never_deleted")

	_, err := pool.Exec(ctx, `DELETE FROM fora.tenants WHERE tenant_id = 't_never_deleted'`)
	requireRefused(t, err, "DELETE")
	_, err = pool.Exec(ctx, `TRUNCATE fora.tenants CASCADE`)
	requireRefused(t, err, "TRUNCATE")
	if !schemaProbe.Exists(t, ctx, dsn,
		`SELECT EXISTS (SELECT 1 FROM fora.tenants WHERE tenant_id = 't_never_deleted')`) {
		t.Fatal("the seat row is gone after the refused DELETE and TRUNCATE")
	}
}

func TestTenantStateMigration_TwoTenantsCannotShareAConsoleHostname(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	insertTenantRow(t, ctx, pool, "t_console_a")
	insertTenantRow(t, ctx, pool, "t_console_b")

	const set = `UPDATE fora.tenants SET console_hostname = 'console.publisher.example' WHERE tenant_id = $1`
	if _, err := pool.Exec(ctx, set, "t_console_a"); err != nil {
		t.Fatalf("give seat A its console hostname: %v", err)
	}
	_, err := pool.Exec(ctx, set, "t_console_b")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("seat B on seat A's console hostname = %v, want a unique violation (23505)", err)
	}
}

// Rows that exist when 000053 runs are seats already serving requests: they
// come out active. A row inserted after it starts pending, with the settings
// columns NULL so the environment settings apply.
func TestTenantStateMigration_ExistingTenantsBecomeActiveNewTenantsStartPending(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	m := schemaProbe.Migrator(t, dsn)
	if err := m.Migrate(tenantStateVersion - 1); err != nil {
		t.Fatalf("migrate to version %d: %v", tenantStateVersion-1, err)
	}
	insertTenantRow(t, ctx, pool, "t_serving")
	if err := m.Migrate(tenantStateVersion); err != nil {
		t.Fatalf("migrate to version %d with one seat row: %v", tenantStateVersion, err)
	}
	insertTenantRow(t, ctx, pool, "t_new")

	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM fora.tenants
		 WHERE tenant_id = 't_serving' AND status = 'active' AND status_reason IS NULL)`) {
		t.Error("a seat stored before 000053 did not come out active")
	}
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM fora.tenants
		 WHERE tenant_id = 't_new' AND status = 'pending' AND console_hostname IS NULL
		   AND terms_uri IS NULL AND terms_digest IS NULL AND default_agent_credits IS NULL)`) {
		t.Error("a seat inserted after 000053 is not pending with NULL settings")
	}
}

// Down removes exactly what up added, so a seat row can be deleted again, and
// up applies cleanly a second time.
func TestTenantStateMigration_DownReversesUpAndUpReapplies(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	m := schemaProbe.Migrator(t, dsn)

	if err := m.Migrate(tenantStateVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d: %v", tenantStateVersion-1, err)
	}
	for _, col := range tenantStateColumns {
		if schemaProbe.HasColumn(t, ctx, dsn, "tenants", col) {
			t.Errorf("after down 000053: fora.tenants still has %s", col)
		}
	}
	if schemaProbe.Exists(t, ctx, dsn, `SELECT EXISTS (SELECT 1 FROM pg_type WHERE typname = 'tenant_status')`) {
		t.Error("after down 000053: the tenant_status type survived")
	}
	insertTenantRow(t, ctx, pool, "t_deletable")
	if _, err := pool.Exec(ctx, `DELETE FROM fora.tenants WHERE tenant_id = 't_deletable'`); err != nil {
		t.Fatalf("after down 000053 a seat row still cannot be deleted: %v", err)
	}

	if err := m.Migrate(tenantStateVersion); err != nil {
		t.Fatalf("migrate up to version %d again: %v", tenantStateVersion, err)
	}
	for _, col := range tenantStateColumns {
		if !schemaProbe.HasColumn(t, ctx, dsn, "tenants", col) {
			t.Errorf("after up 000053 again: fora.tenants is missing %s", col)
		}
	}
}
