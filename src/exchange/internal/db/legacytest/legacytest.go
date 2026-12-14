// Package legacytest writes and reads rows in the shapes a deployment stored
// before an agent registered with each seat separately: a registration on the
// agent's own row, and a system-of-record account with no seat. No production
// path writes these shapes any more, so a test that needs them gets them here,
// by direct statements, beside the migrations that define them. It also runs
// the statements an operator ran by hand to complete the agent-registrations
// step, so a test can show that a later start accepts what they wrote: they are
// SQL text an operator runs, and no production path stands in for them. It is
// test support only; nothing in a production build imports it.
package legacytest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Agent is an agent row as an older Exchange stored it, with its registration
// on the row.
type Agent struct {
	ID           string
	PublicKey    []byte
	BillingRef   string // "" leaves the agent unregistered
	Digest       *string
	RegisteredAt time.Time
}

// SeedAgent stores a. The Exchange schema must still have the registration
// columns on fora.agents (any version up to and including head).
func SeedAgent(tb testing.TB, ctx context.Context, pool *pgxpool.Pool, a Agent) {
	tb.Helper()
	var ref *string
	if a.BillingRef != "" {
		ref = &a.BillingRef
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO fora.agents (agent_id, public_key, billing_ref, accepted_terms_digest, registered_at)
		VALUES ($1, $2, $3, $4, $5)`, a.ID, a.PublicKey, ref, a.Digest, a.RegisteredAt); err != nil {
		tb.Fatalf("seed older agent row %s: %v", a.ID, err)
	}
}

// SeedRegisterAudit stores the Register audit row an older Exchange wrote when
// agentID registered on tenantID at at.
func SeedRegisterAudit(tb testing.TB, ctx context.Context, pool *pgxpool.Pool, agentID, tenantID string, at time.Time) {
	tb.Helper()
	if _, err := pool.Exec(ctx, `
		INSERT INTO fora.audit_log (log_id, actor, source_addr, action, detail, tenant_id, created_at)
		VALUES (gen_random_uuid()::text, $1, '127.0.0.1', 'Register', '{}'::jsonb, $2, $3)`,
		agentID, tenantID, at); err != nil {
		tb.Fatalf("seed Register audit row for %s on %s: %v", agentID, tenantID, err)
	}
}

// AgentColumns reads the registration columns on agentID's row, which the
// Exchange keeps as copied, unused columns.
func AgentColumns(
	tb testing.TB, ctx context.Context, pool *pgxpool.Pool, agentID string,
) (ref, digest *string, at time.Time) {
	tb.Helper()
	if err := pool.QueryRow(ctx, `
		SELECT billing_ref, accepted_terms_digest, registered_at FROM fora.agents WHERE agent_id = $1`,
		agentID).Scan(&ref, &digest, &at); err != nil {
		tb.Fatalf("read agent row %s: %v", agentID, err)
	}
	return ref, digest, at
}

// Account is a system-of-record account as an older Exchange stored it, with
// no seat.
type Account struct {
	BillingRef  string
	Subdomain   string
	Active      bool
	LegalEntity string
	ExtraJSON   string
}

// SeedAccount stores acct. The SoR schema must be at version 1, before
// accounts carried a seat.
func SeedAccount(tb testing.TB, ctx context.Context, pool *pgxpool.Pool, acct Account) {
	tb.Helper()
	if _, err := pool.Exec(ctx, `
		INSERT INTO sor.agent_accounts (billing_ref, subdomain, active, legal_entity, extra)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5::jsonb)`,
		acct.BillingRef, acct.Subdomain, acct.Active, acct.LegalEntity, acct.ExtraJSON); err != nil {
		tb.Fatalf("seed older SoR account %s: %v", acct.BillingRef, err)
	}
}

// AccountTenant reads the seat of the account billingRef; "" when it has none.
func AccountTenant(tb testing.TB, ctx context.Context, pool *pgxpool.Pool, billingRef string) string {
	tb.Helper()
	var tenant *string
	if err := pool.QueryRow(ctx,
		`SELECT tenant_id FROM sor.agent_accounts WHERE billing_ref = $1`, billingRef).Scan(&tenant); err != nil {
		tb.Fatalf("read SoR account %s: %v", billingRef, err)
	}
	if tenant == nil {
		return ""
	}
	return *tenant
}
