-- Reverse of 000002_agent_accounts_tenant.up.sql.
--
-- Restoring UNIQUE (subdomain) fails when one agent already has accounts on
-- two seats. That cannot happen while the deployment serves one seat, which is
-- the only state a rollback of this migration is meant for.

ALTER TABLE sor.agent_accounts DROP CONSTRAINT agent_accounts_tenant_subdomain_key;

ALTER TABLE sor.agent_accounts DROP COLUMN tenant_id;

ALTER TABLE sor.agent_accounts
    ADD CONSTRAINT agent_accounts_subdomain_key UNIQUE (subdomain);
