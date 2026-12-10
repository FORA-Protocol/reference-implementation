-- name: InsertTransactionRequestClaim :execrows
INSERT INTO fora.transaction_request_claims (tenant_id, agent_id, idempotency_key, items_digest)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, agent_id, idempotency_key) DO NOTHING;

-- name: GetTransactionRequestClaim :one
SELECT * FROM fora.transaction_request_claims
 WHERE tenant_id = $1 AND agent_id = $2 AND idempotency_key = $3;

-- name: FinalizeTransactionRequestClaim :execrows
UPDATE fora.transaction_request_claims
   SET response_payload = $4
 WHERE tenant_id = $1 AND agent_id = $2 AND idempotency_key = $3 AND response_payload IS NULL;

-- name: SetTransactionRequestClaimsTenantIfUnassigned :execrows
-- Gives every claim written before the claims carried a seat to the current
-- seat. Only the one-time step current_seat_request_claims writes this.
UPDATE fora.transaction_request_claims
   SET tenant_id = $1
 WHERE tenant_id IS NULL;
