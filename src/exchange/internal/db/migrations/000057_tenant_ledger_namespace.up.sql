-- The seat's ledger namespace: the exact text put in front of every ledger id
-- the seat derives (its accounts and its transfers), so two seats of one
-- deployment never derive the same ledger id.
--
-- The text ends in a colon, and the colon is its only one, so no namespace is a
-- prefix of another. The empty value is allowed too: it derives the ids the
-- ledger already holds, with no special case where the ids are derived.
--
-- No row is filled here. A migration is the same for every deployment and
-- cannot know which seat is this deployment's current seat (ADR-029), so a row
-- that exists when this runs stays NULL, which means unassigned. The one-time
-- step at Exchange startup sets the empty value on the current seat: the seat
-- whose ledger already has history keeps its ids. The unique index lets the
-- empty value be held by one seat and leaves NULL on any number of rows.
--
-- Every seat inserted after this migration gets tenant_id || ':' from the
-- BEFORE INSERT trigger below when its insert gives no value or NULL. So every
-- creation path gets the namespace, including an operator's hand-written INSERT
-- that leaves the column out. An explicit value, such as '', is kept. With the
-- trigger in place, NULL can exist only on a row that existed before this
-- migration ran.
--
-- A tenant id that contains a colon or whitespace fails the CHECK through the
-- trigger's value, so such a seat cannot be created.

ALTER TABLE fora.tenants
    ADD COLUMN ledger_namespace TEXT
        CONSTRAINT tenants_ledger_namespace_check
        CHECK (ledger_namespace = '' OR ledger_namespace ~ '^[^:[:space:]]+:$');

CREATE UNIQUE INDEX tenants_ledger_namespace_key ON fora.tenants (ledger_namespace);

CREATE FUNCTION fora.default_tenant_ledger_namespace() RETURNS TRIGGER AS $$
BEGIN
    IF NEW.ledger_namespace IS NULL THEN
        NEW.ledger_namespace := NEW.tenant_id || ':';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_tenants_default_ledger_namespace
    BEFORE INSERT ON fora.tenants
    FOR EACH ROW EXECUTE FUNCTION fora.default_tenant_ledger_namespace();
