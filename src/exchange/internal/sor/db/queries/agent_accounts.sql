-- name: InsertAgentAccountIfAbsent :one
-- Inserts a new account, or does NOTHING when one already exists for the
-- (tenant, subdomain) pair (never DO UPDATE: a repeat registration must have zero side
-- effects, per ADR-021 D4). When the conflict fires, RETURNING yields zero
-- rows, so the caller sees pgx.ErrNoRows — the repo maps that to the
-- "already exists" success signal, not an error.
INSERT INTO sor.agent_accounts (
    tenant_id, billing_ref, subdomain, email, active,
    legal_entity, jurisdiction_country, jurisdiction_subdivision,
    address_line1, address_line2, address_city, address_region,
    address_postal_code, address_country, extra
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15
)
ON CONFLICT (tenant_id, subdomain) DO NOTHING
RETURNING *;

-- name: GetAgentAccountBySubdomain :one
SELECT * FROM sor.agent_accounts WHERE tenant_id = $1 AND subdomain = $2;

-- name: GetAgentAccountActive :one
SELECT active FROM sor.agent_accounts WHERE billing_ref = $1;

-- name: SetAgentAccountActive :execrows
-- Sets the SoR-owned active flag of one account: the operator's out-of-band
-- approval, or switching an account off. No production path of the Exchange
-- runs it; the operator's switch lives in the SoR itself. The row count lets the
-- caller tell an unknown billing_ref (0) from an update (1).
UPDATE sor.agent_accounts SET active = $2 WHERE billing_ref = $1;

-- name: AssignUnownedAgentAccounts :execrows
-- Gives every account written before accounts carried a seat to the given
-- seat. Accounts that have a seat are not touched, so a repeat changes nothing.
--
-- admin:cross_tenant — DELIBERATELY not filtered by tenant: the rows it changes
-- have no tenant yet. Only the one-time step that moves an older deployment's
-- accounts to its current tenant runs it.
UPDATE sor.agent_accounts SET tenant_id = $1 WHERE tenant_id IS NULL;
