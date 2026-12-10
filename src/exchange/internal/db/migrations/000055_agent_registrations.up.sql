-- An agent's registration on one seat (ADR-026 S2).
--
-- The agent's identity is global: one fora.agents row, one key, in the whole
-- deployment. Its commercial standing is per seat: a separate billing_ref,
-- terms acceptance, system-of-record account and ledger accounts on each seat
-- it registers with. This table holds that per-seat part. Register writes one
-- row per (seat, agent), first write wins, and the paid path reads it joined
-- with the agent row in one query.
--
-- billing_ref is unique across the table, not per seat: it keys the agent's
-- accounts in the system of record and the ledger, which are shared by every
-- seat of the deployment.
--
-- There is no ON DELETE CASCADE: a seat row is never deleted, and an agent row
-- is not deleted while it has registrations.
--
-- fora.agents.billing_ref and fora.agents.accepted_terms_digest stay where
-- they are, as copied and unused columns: a later migration drops them once
-- every deployment has moved its rows here.

CREATE TABLE fora.agent_registrations (
    tenant_id             TEXT        NOT NULL REFERENCES fora.tenants (tenant_id),
    agent_id              TEXT        NOT NULL REFERENCES fora.agents (agent_id),
    billing_ref           TEXT        NOT NULL UNIQUE,
    accepted_terms_digest TEXT,
    registered_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, agent_id)
);

COMMENT ON TABLE fora.agent_registrations IS
    'An agent''s registration on one seat: billing_ref and terms acceptance. '
    'fora.agents.billing_ref and accepted_terms_digest are copied here and unused.';
