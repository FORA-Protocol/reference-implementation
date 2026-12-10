-- One-time steps the Exchange runs at startup, recorded once they have run.
--
-- A step fills data that a migration cannot, because migrations are the same
-- for every deployment and do not know which row is this deployment's own (the
-- current seat, for one). The Exchange runs a step in the transaction that
-- records it, so a step that fails records nothing and runs again on the next
-- start, and a recorded step never runs again.
--
-- Deployment-wide by design: a step belongs to the deployment, not to a seat,
-- so the table has no tenant_id.

CREATE TABLE fora.one_time_steps (
    name   TEXT        PRIMARY KEY,
    ran_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
