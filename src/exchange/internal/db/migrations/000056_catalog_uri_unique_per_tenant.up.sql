-- A catalog URI is unique per seat, not across the deployment (ADR-026, as
-- amended 2026-10-30).
--
-- One site may be listed on two seats of one deployment, and each seat sells
-- its pages under its own terms. Under UNIQUE (uri) the second seat's push of a
-- page the first seat already stores is refused, so the site cannot be sold on
-- both. UNIQUE (tenant_id, uri) keeps what 000012 protected, one owning row per
-- URI, inside each seat: the discovery index is built per seat, and a URI
-- resolves to at most one row of the selected seat.
--
-- The replacement happens now and not at the last step of the move to several
-- seats, because a site listed on two seats cannot have its pages on both
-- until it does.
--
-- resource_id stays the primary key. It is derived from the seat, the site and
-- the publisher's content id, so the same page on two seats is two rows with
-- two resource ids. No row is rewritten: tenant_id is already NOT NULL on every
-- row.
--
-- The down migration restores UNIQUE (uri). It succeeds only while no URI is
-- stored on two seats.

ALTER TABLE fora.catalog
    DROP CONSTRAINT catalog_uri_key,
    ADD CONSTRAINT catalog_tenant_uri_key UNIQUE (tenant_id, uri);
