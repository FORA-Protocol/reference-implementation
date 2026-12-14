package legacytest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ApplyAgentRegistrationsWorkaround completes the agent-registrations step by
// hand on the seat tenantID, with the statements of the manual workaround that
// was published for an Exchange whose step stopped the start when a Register
// audit row named another seat. It assigns every system-of-record account
// without a seat to tenantID, copies every registration stored on fora.agents
// to tenantID, and records the step, so a later start skips it.
//
// Each statement is the published text with the seat literal replaced by $1.
// The operator ran the first on the system-of-record database and the other
// two on the Exchange database; a test keeps both schemas in one database.
func ApplyAgentRegistrationsWorkaround(tb testing.TB, ctx context.Context, pool *pgxpool.Pool, tenantID string) {
	tb.Helper()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE sor.agent_accounts SET tenant_id = $1 WHERE tenant_id IS NULL`, []any{tenantID}},
		{`INSERT INTO fora.agent_registrations (tenant_id, agent_id, billing_ref, accepted_terms_digest, registered_at)
		  SELECT $1, a.agent_id, a.billing_ref, a.accepted_terms_digest,
		         COALESCE((SELECT min(l.created_at) FROM fora.audit_log l
		                    WHERE l.action = 'Register' AND l.actor = a.agent_id AND l.tenant_id = $1),
		                  a.registered_at)
		    FROM fora.agents a
		   WHERE a.billing_ref IS NOT NULL`, []any{tenantID}},
		{`INSERT INTO fora.one_time_steps (name) VALUES ('agent_registrations_to_current_seat')`, nil},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			tb.Fatalf("apply the manual workaround for the agent-registrations step: %v", err)
		}
	}
}
