-- A request claim belongs to one seat (ADR-026).
--
-- The protocol scopes an idempotency key to the caller, and one agent may
-- transact with two seats of one deployment. Under the key (agent_id,
-- idempotency_key), the agent's first purchase on one seat would block the
-- same key on the other seat, and a retry at one seat could be answered from
-- the other seat's claim. tenant_id names the seat the request was made at, and
-- the unique key includes it, so each seat keeps its own claims.
--
-- tenant_id is nullable only for rows written before this migration. A
-- migration is the same for every deployment and cannot know which seat is this
-- deployment's current seat (ADR-029), so no row is filled here. NULL means a
-- row written before the column existed, and such a row belongs to the current
-- seat: the one-time step current_seat_request_claims at Exchange startup sets
-- the current seat on every such row. The Exchange writes the seat on every new
-- claim. NULLS NOT DISTINCT keeps the older rows unique by (agent_id,
-- idempotency_key) until the step has run.
--
-- The primary key is replaced in place, as the catalog key (000056) and the
-- system-of-record account key were. A later migration, before a second seat is
-- activated, makes the column NOT NULL and the constraint the primary key.

ALTER TABLE fora.transaction_request_claims
    ADD COLUMN tenant_id TEXT REFERENCES fora.tenants (tenant_id);

ALTER TABLE fora.transaction_request_claims DROP CONSTRAINT transaction_request_claims_pkey;

ALTER TABLE fora.transaction_request_claims
    ADD CONSTRAINT transaction_request_claims_tenant_agent_key
    UNIQUE NULLS NOT DISTINCT (tenant_id, agent_id, idempotency_key);
