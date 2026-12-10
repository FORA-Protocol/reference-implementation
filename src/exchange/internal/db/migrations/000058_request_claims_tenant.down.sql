-- Reverse of 000058_request_claims_tenant.up.sql.
--
-- Restoring PRIMARY KEY (agent_id, idempotency_key) fails when one agent has
-- already used a key on two seats. That cannot happen while the deployment
-- serves one seat, which is the only state a rollback of this migration is
-- meant for.
--
-- The one-time step current_seat_request_claims fills the column this
-- migration drops, and its record in fora.one_time_steps would otherwise
-- survive the down migration. The record goes with the column: a second
-- upgrade adds the column back NULL, and the step must run again to fill it.
-- No other record is touched.

ALTER TABLE fora.transaction_request_claims
    DROP CONSTRAINT transaction_request_claims_tenant_agent_key;

ALTER TABLE fora.transaction_request_claims
    ADD CONSTRAINT transaction_request_claims_pkey PRIMARY KEY (agent_id, idempotency_key);

ALTER TABLE fora.transaction_request_claims DROP COLUMN tenant_id;

DELETE FROM fora.one_time_steps WHERE name = 'current_seat_request_claims';
