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

// Migration 000055 adds fora.agent_registrations, an agent's registration on
// one seat. These tests check the table's constraints and its down migration
// with direct statements, as the other migration tests in this package do: the
// down migration reaches a schema the head-generated queries cannot run on, and
// the one-time step record it removes has no repository port that writes an
// arbitrary name.

const agentRegistrationsVersion = 55

const (
	// registrationsStep is the one-time step that copies older registrations
	// into the table; its record must not outlive the table.
	registrationsStep = "agent_registrations_to_current_seat"
	// currentSeatStep is the step of 000054's first user; it must survive.
	currentSeatStep = "current_seat"
)

func insertAgentRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string) {
	t.Helper()
	if _, err := pool.Exec(ctx,
		`INSERT INTO fora.agents (agent_id, public_key) VALUES ($1, '\x01'::bytea)`, id); err != nil {
		t.Fatalf("insert agent %q: %v", id, err)
	}
}

func insertRegistration(ctx context.Context, pool *pgxpool.Pool, tenant, agent, ref string) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO fora.agent_registrations (tenant_id, agent_id, billing_ref, accepted_terms_digest)
		VALUES ($1, $2, $3, 'sha256:terms')`, tenant, agent, ref)
	return err
}

func requireSQLState(t *testing.T, err error, code, what string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("%s = %v, want SQLSTATE %s", what, err, code)
	}
}

func TestAgentRegistrationsMigration_TableAndConstraintsAtHead(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)

	if !schemaProbe.HasTable(t, ctx, dsn, "agent_registrations") {
		t.Fatal("fora.agent_registrations is missing at head")
	}
	for _, col := range []string{"tenant_id", "agent_id", "billing_ref", "registered_at"} {
		if !schemaProbe.HasColumnNotNull(t, ctx, dsn, "agent_registrations", col) {
			t.Errorf("fora.agent_registrations.%s is nullable, want NOT NULL", col)
		}
	}
	if schemaProbe.HasColumnNotNull(t, ctx, dsn, "agent_registrations", "accepted_terms_digest") {
		t.Error("fora.agent_registrations.accepted_terms_digest is NOT NULL, want nullable")
	}

	insertTenantRow(t, ctx, pool, "t_reg_a")
	insertTenantRow(t, ctx, pool, "t_reg_b")
	insertAgentRow(t, ctx, pool, "agent_reg")

	// One agent registers on two seats with two references.
	if err := insertRegistration(ctx, pool, "t_reg_a", "agent_reg", "ref_a"); err != nil {
		t.Fatalf("register on seat A: %v", err)
	}
	if err := insertRegistration(ctx, pool, "t_reg_b", "agent_reg", "ref_b"); err != nil {
		t.Fatalf("register the same agent on seat B: %v", err)
	}
	// A second row for the same (seat, agent) is refused.
	requireSQLState(t, insertRegistration(ctx, pool, "t_reg_a", "agent_reg", "ref_a2"),
		"23505", "a second registration on seat A")
	// A reference belongs to one registration in the whole deployment.
	insertAgentRow(t, ctx, pool, "agent_other")
	requireSQLState(t, insertRegistration(ctx, pool, "t_reg_a", "agent_other", "ref_b"),
		"23505", "another agent with seat B's reference")
	// Unknown seat and unknown agent are refused.
	requireSQLState(t, insertRegistration(ctx, pool, "t_unknown", "agent_reg", "ref_u1"),
		"23503", "a registration on an unknown seat")
	requireSQLState(t, insertRegistration(ctx, pool, "t_reg_a", "agent_unknown", "ref_u2"),
		"23503", "a registration of an unknown agent")
}

// Down drops the table and the record of the step that filled it, and nothing
// else: the current_seat record and the agents rows stay. Up then applies again.
func TestAgentRegistrationsMigration_DownDropsTableAndItsStepRecordOnly(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	insertTenantRow(t, ctx, pool, "t_down")
	insertAgentRow(t, ctx, pool, "agent_down")
	if err := insertRegistration(ctx, pool, "t_down", "agent_down", "ref_down"); err != nil {
		t.Fatalf("seed a registration: %v", err)
	}
	for _, step := range []string{registrationsStep, currentSeatStep} {
		if _, err := pool.Exec(ctx, `INSERT INTO fora.one_time_steps (name) VALUES ($1)`, step); err != nil {
			t.Fatalf("record step %q: %v", step, err)
		}
	}

	m := schemaProbe.Migrator(t, dsn)
	if err := m.Migrate(agentRegistrationsVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d: %v", agentRegistrationsVersion-1, err)
	}
	if schemaProbe.HasTable(t, ctx, dsn, "agent_registrations") {
		t.Error("after down 000055: fora.agent_registrations still exists")
	}
	stepRecorded := `SELECT EXISTS (SELECT 1 FROM fora.one_time_steps WHERE name = $1)`
	if schemaProbe.Exists(t, ctx, dsn, stepRecorded, registrationsStep) {
		t.Errorf("after down 000055: the %s record survived", registrationsStep)
	}
	if !schemaProbe.Exists(t, ctx, dsn, stepRecorded, currentSeatStep) {
		t.Errorf("after down 000055: the %s record is gone", currentSeatStep)
	}
	if !schemaProbe.Exists(t, ctx, dsn,
		`SELECT EXISTS (SELECT 1 FROM fora.agents WHERE agent_id = 'agent_down')`) {
		t.Error("after down 000055: the agent row is gone")
	}

	if err := m.Migrate(agentRegistrationsVersion); err != nil {
		t.Fatalf("migrate up to version %d again: %v", agentRegistrationsVersion, err)
	}
	if !schemaProbe.HasTable(t, ctx, dsn, "agent_registrations") {
		t.Error("after up 000055 again: fora.agent_registrations is missing")
	}
}
