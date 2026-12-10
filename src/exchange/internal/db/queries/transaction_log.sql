-- name: CreateTransaction :one
-- Writes the full transaction row. The handler MUST await this commit before
-- returning the signed URL to the caller (write-before-sign invariant).
INSERT INTO fora.transaction_log (
    transaction_id, idempotency_key, tenant_id, agent_id, resource_id,
    offer_id, agent_identity_hash, signed_url_hash, expiry,
    billing_id, unit_cost, currency, consumed_unit, result_payload
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
RETURNING *;

-- name: GetTransactionByTenantAndIdempotencyKey :one
-- Idempotency lookup: return the tenant's prior transaction for the same
-- derived idempotency_key. The replay probe reads through this, so a retry at
-- one tenant is never answered from another tenant's row.
SELECT * FROM fora.transaction_log WHERE tenant_id = $1 AND idempotency_key = $2;

-- name: GetTransactionByID :one
-- Read a transaction by its public transaction_id (the value the resolve /
-- ExecuteTransaction response returns). Unique-key audit read: it is keyed on
-- a globally-unique id and is not tenant-filtered; the returned row carries tenant_id so callers scope/assert
-- the tenant binding themselves.
SELECT * FROM fora.transaction_log WHERE transaction_id = $1;

-- name: GetTransactionByTenantAndID :one
-- Reads one tenant's transaction. A caller that reads on behalf of a tenant
-- uses this rather than GetTransactionByID, so the tenant predicate is part of
-- the query and not a check every such caller has to remember.
SELECT * FROM fora.transaction_log WHERE tenant_id = $1 AND transaction_id = $2;
