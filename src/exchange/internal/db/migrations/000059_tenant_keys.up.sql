-- The rotation history of each seat's signing keys (design S3, the rotation
-- command). The key files in the seat's key folder hold the keys; this table
-- holds when each key was published, when it began to sign and when it was
-- retired, so the rotation command's next step depends on recorded times and
-- never on a file's modification time.
--
-- published_at is when the key's file was added to the folder, so the key is
-- in the seat's key directory from then on. switched_at is when the seat's
-- ed25519_key_ref was set to it; NULL means it has never signed. retired_at is
-- when its file was deleted, at the end of the retention or at once when the
-- key was revoked; NULL means its file is meant to be in the folder.
--
-- A key that existed before its seat's first rotation (the one the setup
-- command or the boot fixture created) has no row while it signs. It gets one
-- when it stops signing or is revoked, dated at that moment, because nothing
-- recorded when it was published.

CREATE TABLE fora.tenant_keys (
    tenant_id    TEXT        NOT NULL REFERENCES fora.tenants (tenant_id) ON DELETE CASCADE,
    key_ref      TEXT        NOT NULL,
    published_at TIMESTAMPTZ NOT NULL,
    switched_at  TIMESTAMPTZ,
    retired_at   TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, key_ref)
);
