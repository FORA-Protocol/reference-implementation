-- name: RecordTenantKeyPublished :execrows
-- Records that the key's file was added to the seat's key folder. Zero rows
-- means the key was recorded already; its times are left as they are.
INSERT INTO fora.tenant_keys (tenant_id, key_ref, published_at)
VALUES ($1, $2, $3)
ON CONFLICT (tenant_id, key_ref) DO NOTHING;

-- name: RecordTenantKeySwitched :execrows
-- Records that the key began to sign. Only a key that has never signed and is
-- not retired matches, so zero rows means there is no such next key.
UPDATE fora.tenant_keys
   SET switched_at = $3
 WHERE tenant_id = $1 AND key_ref = $2 AND switched_at IS NULL AND retired_at IS NULL;

-- name: RecordTenantKeyStoppedSigning :exec
-- Gives the key that signed before the seat's first rotation its row when it
-- stops signing, with both times at that moment. A key with a row keeps it.
INSERT INTO fora.tenant_keys (tenant_id, key_ref, published_at, switched_at)
VALUES ($1, $2, $3, $3)
ON CONFLICT (tenant_id, key_ref) DO NOTHING;

-- name: RecordTenantKeyRetired :execrows
-- Records that the key's file was deleted. A key with no row gets one, dated at
-- that moment. Zero rows means the key was retired already.
INSERT INTO fora.tenant_keys (tenant_id, key_ref, published_at, retired_at)
VALUES ($1, $2, $3, $3)
ON CONFLICT (tenant_id, key_ref) DO UPDATE
   SET retired_at = EXCLUDED.retired_at
 WHERE fora.tenant_keys.retired_at IS NULL;

-- name: ListTenantKeys :many
-- The seat's key history, oldest publication first.
SELECT tenant_id, key_ref, published_at, switched_at, retired_at
  FROM fora.tenant_keys
 WHERE tenant_id = $1
 ORDER BY published_at, key_ref;
