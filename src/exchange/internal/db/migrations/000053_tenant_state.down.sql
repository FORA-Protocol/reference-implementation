-- Reverse of 000053_tenant_state.up.sql: removes only what it added.

DROP TRIGGER IF EXISTS trg_tenants_no_truncate ON fora.tenants;
DROP TRIGGER IF EXISTS trg_tenants_no_delete ON fora.tenants;
DROP FUNCTION IF EXISTS fora.refuse_tenant_delete();

DROP INDEX IF EXISTS fora.tenants_domain_lower_key;
DROP INDEX IF EXISTS fora.tenants_console_hostname_key;

ALTER TABLE fora.tenants
    DROP COLUMN IF EXISTS default_agent_credits,
    DROP COLUMN IF EXISTS terms_digest,
    DROP COLUMN IF EXISTS terms_uri,
    DROP COLUMN IF EXISTS console_hostname,
    DROP COLUMN IF EXISTS status_changed_at,
    DROP COLUMN IF EXISTS status_reason,
    DROP COLUMN IF EXISTS status;

DROP TYPE IF EXISTS fora.tenant_status;
