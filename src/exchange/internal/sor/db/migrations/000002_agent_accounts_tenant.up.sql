-- An agent account belongs to one seat (ADR-026 S2).
--
-- The agent's identity stays global, but its commercial account is per seat:
-- the same agent (the same subdomain) has a separate account, billing_ref and
-- active flag on each seat it registers with. tenant_id names the seat. It is
-- the seat's id in the Exchange's own database; this database has no tenants
-- table, so there is no foreign key.
--
-- tenant_id is nullable only for rows written before this migration. The
-- Exchange fills them with its current seat in a one-time step at startup, and
-- every new account carries its seat. NULLS NOT DISTINCT keeps those older
-- rows unique by subdomain until then.
--
-- billing_ref stays the primary key: it is unique per registration, so the
-- status read (IsActive) and the operator's switch stay keyed by it alone.

ALTER TABLE sor.agent_accounts ADD COLUMN tenant_id TEXT;

ALTER TABLE sor.agent_accounts DROP CONSTRAINT agent_accounts_subdomain_key;

ALTER TABLE sor.agent_accounts
    ADD CONSTRAINT agent_accounts_tenant_subdomain_key
    UNIQUE NULLS NOT DISTINCT (tenant_id, subdomain);
