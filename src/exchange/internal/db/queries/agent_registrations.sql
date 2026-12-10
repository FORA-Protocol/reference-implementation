-- name: InsertAgentRegistrationIfAbsent :one
-- Stores an agent's registration on one seat, first write wins. A second
-- registration for the same (seat, agent) does NOTHING and returns zero rows
-- (pgx.ErrNoRows), so a stored billing_ref and terms acceptance are never
-- overwritten (ADR-021 D4).
--
-- The conflict has no target on purpose. Two concurrent first registrations of
-- one agent on one seat carry the same billing_ref (the system of record
-- returns its stored one to both), so the second insert collides on the
-- billing_ref index as well as on the primary key, and Postgres may report
-- either one first. A targeted ON CONFLICT would turn the billing_ref collision
-- into an error; without a target both resolve to DO NOTHING, and the caller's
-- re-read by (seat, agent) finds the winner's row. Both are written by this one statement, so an
-- account can never carry the billing_ref of one registration and the digest
-- of another.
INSERT INTO fora.agent_registrations (tenant_id, agent_id, billing_ref, accepted_terms_digest)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetAgentRegistration :one
SELECT * FROM fora.agent_registrations WHERE tenant_id = $1 AND agent_id = $2;

-- name: ListRegisterAuditOnOtherTenants :many
-- The agents an older deployment registered on a seat other than tenant_id,
-- by the Register audit rows that record it. The one-time step that moves the
-- older registrations to the current seat refuses to run while any exist: the
-- registration columns on fora.agents carry no seat, so such an agent's
-- account cannot be placed on a seat with certainty.
--
-- admin:cross_tenant — DELIBERATELY reads the audit rows of every tenant except
-- tenant_id. The step exists to find registrations on other tenants, so a
-- tenant filter here would hide exactly what it looks for.
SELECT DISTINCT actor, tenant_id
  FROM fora.audit_log
 WHERE action = 'Register' AND tenant_id <> sqlc.arg(tenant_id) AND actor IS NOT NULL
 ORDER BY actor, tenant_id;

-- name: CopyAgentRegistrationsToTenant :execrows
-- Copies every registration an older deployment stored on fora.agents to the
-- seat tenant_id, keeping billing_ref and the accepted terms digest. The time
-- is the agent's first Register audit row on that seat where one exists, and
-- otherwise the agent row's registered_at, its first sighting. The agent rows
-- are not changed.
INSERT INTO fora.agent_registrations (tenant_id, agent_id, billing_ref, accepted_terms_digest, registered_at)
SELECT sqlc.arg(tenant_id), a.agent_id, a.billing_ref, a.accepted_terms_digest,
       COALESCE((SELECT min(l.created_at) FROM fora.audit_log l
                  WHERE l.action = 'Register' AND l.actor = a.agent_id
                    AND l.tenant_id = sqlc.arg(tenant_id)),
                a.registered_at)
  FROM fora.agents a
 WHERE a.billing_ref IS NOT NULL;
