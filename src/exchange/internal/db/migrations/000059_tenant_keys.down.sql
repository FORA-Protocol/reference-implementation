-- Reverse of 000059_tenant_keys.up.sql. The key files stay in the seat
-- folders; only their rotation history goes.

DROP TABLE IF EXISTS fora.tenant_keys;
