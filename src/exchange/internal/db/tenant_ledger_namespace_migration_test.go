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

// Migration 000057 gives every seat a ledger namespace: the text put in front of
// every ledger id the seat derives. NULL is an unassigned seat and may be held
// by any number of rows; the empty value is the upgraded deployment's current
// seat and may be held by one; every other value is one or more characters
// that are neither a colon nor whitespace, and then a colon. These are
// properties of the schema, so this file proves them with direct statements
// against the migrated database, as the other migration tests in this package
// do: the repository leaves the column to the insert trigger, so it cannot
// write the values under test.
//
// The BEFORE INSERT trigger fills tenant_id || ':' when an insert gives no
// value or NULL, so an operator's hand-written INSERT gets the namespace too,
// and keeps an explicit value such as ''.

// ledgerNamespaceVersion is the migration under test; the version below it is
// the schema before it.
const ledgerNamespaceVersion = 57

const setLedgerNamespace = `UPDATE fora.tenants SET ledger_namespace = $2 WHERE tenant_id = $1`

// requireViolation asserts err is a Postgres error with SQLSTATE code.
func requireViolation(t *testing.T, err error, code, what string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("%s = %v, want SQLSTATE %s", what, err, code)
	}
}

func TestLedgerNamespaceMigration_ColumnAndIndexExistAtHead(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	if !schemaProbe.HasColumnType(t, ctx, dsn, "tenants", "ledger_namespace", "text") {
		t.Error("fora.tenants.ledger_namespace is missing or not text")
	}
	if schemaProbe.HasColumnNotNull(t, ctx, dsn, "tenants", "ledger_namespace") {
		t.Error("fora.tenants.ledger_namespace is NOT NULL; NULL must mean unassigned")
	}
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_indexes
		 WHERE schemaname = 'fora' AND indexname = 'tenants_ledger_namespace_key'
		   AND indexdef LIKE 'CREATE UNIQUE INDEX%')`) {
		t.Error("the unique index tenants_ledger_namespace_key is missing")
	}
}

func TestLedgerNamespaceMigration_NullOnManySeatsEmptyOnOne(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	for _, id := range []string{"t_null_a", "t_null_b"} {
		insertTenantRow(t, ctx, pool, id)
		if _, err := pool.Exec(ctx, setLedgerNamespace, id, nil); err != nil {
			t.Fatalf("a NULL namespace on %s was refused: %v", id, err)
		}
	}
	if _, err := pool.Exec(ctx, setLedgerNamespace, "t_null_a", ""); err != nil {
		t.Fatalf("the empty namespace on one seat was refused: %v", err)
	}
	_, err := pool.Exec(ctx, setLedgerNamespace, "t_null_b", "")
	requireViolation(t, err, "23505", "the empty namespace on a second seat")
}

func TestLedgerNamespaceMigration_CheckAcceptsAWordAndOneColon(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	insertTenantRow(t, ctx, pool, "t_check")

	for _, ok := range []string{"a:", "tenant-x:"} {
		if _, err := pool.Exec(ctx, setLedgerNamespace, "t_check", ok); err != nil {
			t.Errorf("namespace %q was refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"a", "a:b:", ":", " :"} {
		_, err := pool.Exec(ctx, setLedgerNamespace, "t_check", bad)
		requireViolation(t, err, "23514", "namespace "+bad)
	}
}

// ledgerNamespaceRow is the seat row's domain, key reference and status, the
// columns the migration must leave alone.
func ledgerNamespaceRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string) [3]string {
	t.Helper()
	var row [3]string
	if err := pool.QueryRow(ctx, `
		SELECT domain, ed25519_key_ref, status::text FROM fora.tenants WHERE tenant_id = $1`, id,
	).Scan(&row[0], &row[1], &row[2]); err != nil {
		t.Fatalf("read seat row %s: %v", id, err)
	}
	return row
}

// Rows stored at version 56 come out of up with a NULL namespace and their other
// columns unchanged, and survive down the same way; up applies again cleanly.
func TestLedgerNamespaceMigration_RowsSurviveUpAndDown(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	m := schemaProbe.Migrator(t, dsn)
	if err := m.Migrate(ledgerNamespaceVersion - 1); err != nil {
		t.Fatalf("migrate to version %d: %v", ledgerNamespaceVersion-1, err)
	}
	if schemaProbe.HasColumn(t, ctx, dsn, "tenants", "ledger_namespace") {
		t.Fatal("after down 000057: fora.tenants still has ledger_namespace")
	}
	for _, id := range []string{"t_old_a", "t_old_b"} {
		insertTenantRow(t, ctx, pool, id)
	}
	before := ledgerNamespaceRow(t, ctx, pool, "t_old_a")

	if err := m.Migrate(ledgerNamespaceVersion); err != nil {
		t.Fatalf("migrate to version %d with two seat rows: %v", ledgerNamespaceVersion, err)
	}
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT (SELECT count(*) FROM fora.tenants
		 WHERE tenant_id IN ('t_old_a', 't_old_b') AND ledger_namespace IS NULL) = 2`) {
		t.Error("a seat stored before 000057 does not have a NULL namespace")
	}
	if got := ledgerNamespaceRow(t, ctx, pool, "t_old_a"); got != before {
		t.Errorf("after up 000057 the seat row is %v, want %v", got, before)
	}
	if _, err := pool.Exec(ctx, setLedgerNamespace, "t_old_a", ""); err != nil {
		t.Fatalf("set the empty namespace: %v", err)
	}

	if err := m.Migrate(ledgerNamespaceVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d with populated rows: %v", ledgerNamespaceVersion-1, err)
	}
	if got := ledgerNamespaceRow(t, ctx, pool, "t_old_a"); got != before {
		t.Errorf("after down 000057 the seat row is %v, want %v", got, before)
	}
	if schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'tenants_ledger_namespace_key')`) {
		t.Error("after down 000057 the unique index survived")
	}
	if schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'default_tenant_ledger_namespace')`) {
		t.Error("after down 000057 the trigger function survived")
	}
	if err := m.Migrate(ledgerNamespaceVersion); err != nil {
		t.Fatalf("migrate up to version %d again: %v", ledgerNamespaceVersion, err)
	}
}

// namespaceOf reads the stored ledger namespace of seat id, nil for NULL.
func namespaceOf(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string) *string {
	t.Helper()
	var ns *string
	if err := pool.QueryRow(ctx,
		`SELECT ledger_namespace FROM fora.tenants WHERE tenant_id = $1`, id).Scan(&ns); err != nil {
		t.Fatalf("read the namespace of %s: %v", id, err)
	}
	return ns
}

func requireNamespace(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id, want string) {
	t.Helper()
	if got := namespaceOf(t, ctx, pool, id); got == nil || *got != want {
		t.Errorf("namespace of %s = %v, want %q", id, got, want)
	}
}

// An INSERT that leaves the column out, written the way the operator seed
// script writes it, stores tenant_id || ':'.
func TestLedgerNamespaceTrigger_OmittedColumnGetsTenantID(t *testing.T) {
	ctx := context.Background()
	pool := tenantStatePool(t, ctx, sharedb.AcquireTestDSN(t, ctx, sharedPG))
	if _, err := pool.Exec(ctx, `
		INSERT INTO fora.tenants (
		    tenant_id, domain, ed25519_key_ref, reporting_policy,
		    activate_new_agents_by_default, allow_broker_relay
		) VALUES ('t_seed', 'seed.exchange.example', 'exchange-primary', '{}', TRUE, TRUE)
		ON CONFLICT (tenant_id) DO NOTHING`); err != nil {
		t.Fatalf("the seed-script INSERT: %v", err)
	}
	requireNamespace(t, ctx, pool, "t_seed", "t_seed:")
}

// An explicit ” is kept, and an explicit NULL becomes tenant_id || ':'.
func TestLedgerNamespaceTrigger_ExplicitValues(t *testing.T) {
	ctx := context.Background()
	pool := tenantStatePool(t, ctx, sharedb.AcquireTestDSN(t, ctx, sharedPG))
	const insert = `
		INSERT INTO fora.tenants (tenant_id, domain, ed25519_key_ref, reporting_policy, ledger_namespace)
		VALUES ($1, $1 || '.exchange.example', 'secret://ed25519/' || $1, '{}', $2)`
	if _, err := pool.Exec(ctx, insert, "t_empty", ""); err != nil {
		t.Fatalf("insert with an explicit '': %v", err)
	}
	requireNamespace(t, ctx, pool, "t_empty", "")
	if _, err := pool.Exec(ctx, insert, "t_nullns", nil); err != nil {
		t.Fatalf("insert with an explicit NULL: %v", err)
	}
	requireNamespace(t, ctx, pool, "t_nullns", "t_nullns:")
}

// A tenant id with a colon or whitespace is refused by the CHECK through the
// trigger's value, so a hand-written INSERT cannot create such a seat either.
func TestLedgerNamespaceTrigger_UnsafeTenantIDRefused(t *testing.T) {
	ctx := context.Background()
	pool := tenantStatePool(t, ctx, sharedb.AcquireTestDSN(t, ctx, sharedPG))
	for _, bad := range []string{"a:b", "a b", ""} {
		_, err := pool.Exec(ctx, `
			INSERT INTO fora.tenants (tenant_id, domain, ed25519_key_ref, reporting_policy)
			VALUES ($1, 'bad.exchange.example', 'k', '{}')`, bad)
		requireViolation(t, err, "23514", "tenant id "+bad)
	}
}
