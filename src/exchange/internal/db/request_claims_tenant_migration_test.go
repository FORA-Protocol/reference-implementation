//go:build integration

package db_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
)

// Migration 000058 gives every request claim a seat: tenant_id, a foreign key
// to fora.tenants, and the unique key (tenant_id, agent_id, idempotency_key)
// in place of the primary key (agent_id, idempotency_key). NULL is a claim
// written before the column existed. NULLS NOT DISTINCT keeps such claims
// unique by agent and key until the one-time step gives them the current seat.
// These are properties of the schema, so this file proves them with direct
// statements against the migrated database, as the other migration tests in
// this package do.

// requestClaimsTenantVersion is the migration under test; the version below
// it is the schema before it.
const requestClaimsTenantVersion = 58

const insertSeatClaim = `
	INSERT INTO fora.transaction_request_claims (tenant_id, agent_id, idempotency_key, items_digest)
	VALUES ($1, $2, $3, sha256(convert_to($3::text, 'UTF8')))`

func TestRequestClaimsTenantMigration_ColumnForeignKeyAndUniqueKeyAtHead(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	if !schemaProbe.HasColumnType(t, ctx, dsn, "transaction_request_claims", "tenant_id", "text") {
		t.Error("fora.transaction_request_claims.tenant_id is missing or not text")
	}
	if schemaProbe.HasColumnNotNull(t, ctx, dsn, "transaction_request_claims", "tenant_id") {
		t.Error("tenant_id is NOT NULL; NULL must mean a claim written before the column")
	}
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_constraint
		 WHERE conrelid = 'fora.transaction_request_claims'::regclass AND contype = 'f'
		   AND confrelid = 'fora.tenants'::regclass)`) {
		t.Error("tenant_id has no foreign key to fora.tenants")
	}
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_constraint
		 WHERE conname = 'transaction_request_claims_tenant_agent_key' AND contype = 'u'
		   AND pg_get_constraintdef(oid) = 'UNIQUE NULLS NOT DISTINCT (tenant_id, agent_id, idempotency_key)')`) {
		t.Error("the unique key (tenant_id, agent_id, idempotency_key) NULLS NOT DISTINCT is missing")
	}
	if schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_constraint
		 WHERE conrelid = 'fora.transaction_request_claims'::regclass AND contype = 'p')`) {
		t.Error("the claims table still has a primary key; the unique key replaces it")
	}
}

func TestRequestClaimsTenantMigration_UniqueKeyPerTenant(t *testing.T) {
	ctx := context.Background()
	pool := tenantStatePool(t, ctx, sharedb.AcquireTestDSN(t, ctx, sharedPG))
	for _, id := range []string{"t_claim_a", "t_claim_b"} {
		insertTenantRow(t, ctx, pool, id)
	}
	for _, id := range []string{"t_claim_a", "t_claim_b"} {
		if _, err := pool.Exec(ctx, insertSeatClaim, id, "agent.example", "key-1"); err != nil {
			t.Fatalf("one agent's key on seat %s was refused: %v", id, err)
		}
	}
	_, err := pool.Exec(ctx, insertSeatClaim, "t_claim_a", "agent.example", "key-1")
	requireViolation(t, err, "23505", "the same agent and key twice on one seat")

	if _, err := pool.Exec(ctx, insertSeatClaim, nil, "agent.example", "key-1"); err != nil {
		t.Fatalf("a claim without a seat beside seat claims of the same key was refused: %v", err)
	}
	_, err = pool.Exec(ctx, insertSeatClaim, nil, "agent.example", "key-1")
	requireViolation(t, err, "23505", "the same agent and key twice without a seat")

	_, err = pool.Exec(ctx, insertSeatClaim, "t_claim_none", "agent.example", "key-2")
	requireViolation(t, err, "23503", "a claim naming no seat")
}

// claimRow is a claim's digest, payload and creation time, the columns the
// migration must leave alone.
func claimRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, agentID, key string) string {
	t.Helper()
	var row string
	if err := pool.QueryRow(ctx, `
		SELECT encode(items_digest, 'hex') || '|' || coalesce(encode(response_payload, 'hex'), 'NULL')
		       || '|' || created_at::text
		  FROM fora.transaction_request_claims WHERE agent_id = $1 AND idempotency_key = $2`, agentID, key,
	).Scan(&row); err != nil {
		t.Fatalf("read claim %s/%s: %v", agentID, key, err)
	}
	return row
}

// Claims stored at version 57 come out of up with a NULL seat and their other
// columns unchanged, and survive down the same way. Down restores the old
// primary key and removes the step record, so a second upgrade runs the step
// again; up applies again cleanly.
func TestRequestClaimsTenantMigration_RowsSurviveUpAndDown(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	m := schemaProbe.Migrator(t, dsn)
	if err := m.Migrate(requestClaimsTenantVersion - 1); err != nil {
		t.Fatalf("migrate to version %d: %v", requestClaimsTenantVersion-1, err)
	}
	if schemaProbe.HasColumn(t, ctx, dsn, "transaction_request_claims", "tenant_id") {
		t.Fatal("after down 000058: the claims table still has tenant_id")
	}
	insertTenantRow(t, ctx, pool, "t_claim_old")
	for _, key := range []string{"old-1", "old-2"} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO fora.transaction_request_claims (agent_id, idempotency_key, items_digest, response_payload)
			VALUES ('agent.example', $1::text, sha256(convert_to($1::text, 'UTF8')), convert_to($1::text, 'UTF8'))`, key); err != nil {
			t.Fatalf("store a claim at version %d: %v", requestClaimsTenantVersion-1, err)
		}
	}
	before := claimRow(t, ctx, pool, "agent.example", "old-1")

	if err := m.Migrate(requestClaimsTenantVersion); err != nil {
		t.Fatalf("migrate to version %d with two claims: %v", requestClaimsTenantVersion, err)
	}
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT (SELECT count(*) FROM fora.transaction_request_claims
		 WHERE idempotency_key IN ('old-1', 'old-2') AND tenant_id IS NULL) = 2`) {
		t.Error("a claim stored before 000058 does not have a NULL seat")
	}
	if got := claimRow(t, ctx, pool, "agent.example", "old-1"); got != before {
		t.Errorf("after up 000058 the claim is %s, want %s", got, before)
	}
	if _, err := pool.Exec(ctx, `UPDATE fora.transaction_request_claims SET tenant_id = 't_claim_old'`); err != nil {
		t.Fatalf("give the claims a seat: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO fora.one_time_steps (name) VALUES ('current_seat_request_claims'), ('current_seat')`); err != nil {
		t.Fatalf("record the steps: %v", err)
	}

	if err := m.Migrate(requestClaimsTenantVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d with populated claims: %v", requestClaimsTenantVersion-1, err)
	}
	if got := claimRow(t, ctx, pool, "agent.example", "old-1"); got != before {
		t.Errorf("after down 000058 the claim is %s, want %s", got, before)
	}
	requireClaimsSchemaBeforeTenant(t, ctx, dsn)
	if err := m.Migrate(requestClaimsTenantVersion); err != nil {
		t.Fatalf("migrate up to version %d again: %v", requestClaimsTenantVersion, err)
	}
}

// requireClaimsSchemaBeforeTenant asserts what down 000058 leaves: the old
// primary key, no record of the request-claims step, and every other step's
// record kept.
func requireClaimsSchemaBeforeTenant(t *testing.T, ctx context.Context, dsn string) {
	t.Helper()
	if !schemaProbe.Exists(t, ctx, dsn, `
		SELECT EXISTS (SELECT 1 FROM pg_constraint
		 WHERE conname = 'transaction_request_claims_pkey'
		   AND pg_get_constraintdef(oid) = 'PRIMARY KEY (agent_id, idempotency_key)')`) {
		t.Error("after down 000058 the primary key (agent_id, idempotency_key) is not restored")
	}
	if schemaProbe.Exists(t, ctx, dsn,
		`SELECT EXISTS (SELECT 1 FROM fora.one_time_steps WHERE name = 'current_seat_request_claims')`) {
		t.Error("after down 000058 the step record survived")
	}
	if !schemaProbe.Exists(t, ctx, dsn,
		`SELECT EXISTS (SELECT 1 FROM fora.one_time_steps WHERE name = 'current_seat')`) {
		t.Error("down 000058 removed another step's record")
	}
}
