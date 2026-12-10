-- Restores UNIQUE (uri). Fails while any URI is stored on two seats.

ALTER TABLE fora.catalog
    DROP CONSTRAINT catalog_tenant_uri_key,
    ADD CONSTRAINT catalog_uri_key UNIQUE (uri);
