-- A seat's state, its console hostname and its own business settings.
--
-- One Exchange process serves several seats (ADR-026). Each fora.tenants row is
-- one seat, selected by the Host a request arrives on. This migration adds what
-- the Exchange needs to serve a seat apart from the others:
--
--   * status, status_reason, status_changed_at: the seat's lifecycle. A pending
--     seat is being set up, an active seat does business, a suspended seat
--     refuses new business and still serves old business. Rows that exist when
--     this migration runs are seats that already serve requests, so they become
--     active; a seat created after it starts pending.
--   * console_hostname: the hostname of the seat's publisher console. NULL until
--     the seat has one. Two seats cannot share it, in any letter case, because
--     hostnames are case-insensitive and the console lookup matches it so.
--   * terms_uri, terms_digest, default_agent_credits: the seat's own terms and
--     welcome credit. NULL means the Exchange's environment setting applies; a
--     value on the row wins.
--
-- A seat row is never deleted. Deleting a seat that has no transactions would
-- cascade to its catalog, listings and grants, so a trigger refuses every
-- DELETE and every TRUNCATE of fora.tenants, whatever role runs it.

CREATE TYPE fora.tenant_status AS ENUM ('pending', 'active', 'suspended');

ALTER TABLE fora.tenants
    ADD COLUMN status fora.tenant_status NOT NULL DEFAULT 'active',
    ADD COLUMN status_reason TEXT,
    ADD COLUMN status_changed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN console_hostname TEXT,
    ADD COLUMN terms_uri TEXT,
    ADD COLUMN terms_digest TEXT,
    ADD COLUMN default_agent_credits JSONB
        CHECK (default_agent_credits IS NULL OR jsonb_typeof(default_agent_credits) = 'object');

CREATE UNIQUE INDEX tenants_console_hostname_key ON fora.tenants (lower(console_hostname));

-- The seat is selected by the request Host, which compares without case, so
-- the seat's domain is unique in any letter case too. The existing UNIQUE on
-- domain compares case-sensitively and stays.
CREATE UNIQUE INDEX tenants_domain_lower_key ON fora.tenants (lower(domain));

-- Existing rows took 'active' above; a seat created from now on starts pending.
ALTER TABLE fora.tenants ALTER COLUMN status SET DEFAULT 'pending';

CREATE FUNCTION fora.refuse_tenant_delete() RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'fora.tenants rows are never deleted: % is prohibited', TG_OP;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_tenants_no_delete
    BEFORE DELETE ON fora.tenants
    FOR EACH ROW EXECUTE FUNCTION fora.refuse_tenant_delete();

CREATE TRIGGER trg_tenants_no_truncate
    BEFORE TRUNCATE ON fora.tenants
    FOR EACH STATEMENT EXECUTE FUNCTION fora.refuse_tenant_delete();
