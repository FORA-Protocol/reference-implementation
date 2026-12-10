-- name: GetAgent :one
SELECT * FROM fora.agents WHERE agent_id = $1;

-- name: UpsertAgent :one
INSERT INTO fora.agents (agent_id, public_key, discovery_url, requester_type)
VALUES ($1, $2, $3, $4)
ON CONFLICT (agent_id) DO UPDATE
    SET public_key = EXCLUDED.public_key,
        discovery_url = EXCLUDED.discovery_url,
        requester_type = EXCLUDED.requester_type
RETURNING *;

-- name: GetAgentOnTenant :one
-- The agent row and its registration on one seat, in one read: the paid path
-- and the account RPCs need both and read them together (ADR-026 S2). The
-- registration columns are NULL when the agent has not registered on that seat.
SELECT a.agent_id, a.public_key, a.discovery_url, a.requester_type, a.registered_at,
       r.billing_ref AS registration_billing_ref,
       r.accepted_terms_digest AS registration_accepted_terms_digest,
       r.registered_at AS registration_registered_at
  FROM fora.agents a
  LEFT JOIN fora.agent_registrations r
    ON r.agent_id = a.agent_id AND r.tenant_id = sqlc.arg(tenant_id)
 WHERE a.agent_id = sqlc.arg(agent_id);
