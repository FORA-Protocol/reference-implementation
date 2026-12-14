-- name: GetTenantByDomain :one
SELECT * FROM fora.tenants WHERE domain = $1;

-- name: GetTenantByID :one
SELECT * FROM fora.tenants WHERE tenant_id = $1;

-- name: InsertTenant :one
-- Creates one Exchange seat. `domain` is the hostname the seat answers on --
-- the value EXCHANGE_DOMAIN carries -- not a publisher's site. The signing
-- scheme and the CloudFront key-pair id are NOT here: those describe one site
-- and live on fora.publisher_domains. What the seat holds is the private-key
-- side, ed25519_key_ref and rsa_key_ref. The seat's ledger namespace is its
-- tenant id and a colon, set by the insert trigger of migration 000057.
INSERT INTO fora.tenants (
    tenant_id, domain, ed25519_key_ref, reporting_policy, rsa_key_ref
) VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: CreateTenantIfAbsent :one
-- Creates a seat an operator's boot fixture declares (ADR-029), with both of its
-- policies, unless a seat already holds this tenant id or this domain. A stored
-- seat is left exactly as it is, whatever the fixture says now, so a boot after
-- the first changes nothing that a product surface or an operator set since. A
-- conflict on either key returns no row; the caller reads the seat back by its
-- id to tell a seat that is already stored from a domain another seat holds.
-- The seat's ledger namespace is its tenant id and a colon, set by the insert
-- trigger of migration 000057.
INSERT INTO fora.tenants (
    tenant_id, domain, ed25519_key_ref, rsa_key_ref,
    allow_broker_relay, activate_new_agents_by_default,
    status, console_hostname, terms_uri, terms_digest, default_agent_credits
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: SetTenantStatus :execrows
-- Moves a seat to another lifecycle state with the reason the operator gave,
-- and records when. The setup command's activation, suspend and resume are the
-- writers. Returns rows-affected, so a call for a missing seat is a detectable
-- no-op rather than a silent success.
UPDATE fora.tenants
   SET status = $2,
       status_reason = $3,
       status_changed_at = now()
 WHERE tenant_id = $1;

-- name: SetTenantEd25519KeyRef :execrows
-- Names the key file in the seat's key folder that signs its offers and
-- delivery URLs. Key rotation is the writer: it switches the reference once the
-- next key has been published for the lead time. Returns rows-affected, so a
-- call for a missing seat is a detectable no-op.
UPDATE fora.tenants
   SET ed25519_key_ref = $2
 WHERE tenant_id = $1;

-- name: SetTenantAllowBrokerRelay :execrows
-- Flips the broker-relay opt-in for a tenant. Admin / fixture path; the
-- column defaults to FALSE on insert so this is only needed when a tenant
-- explicitly opts into broker-on-behalf reporting.
-- Returns rows-affected so a call for a missing tenant is a detectable no-op
-- rather than a silent success.
UPDATE fora.tenants
   SET allow_broker_relay = $2
 WHERE tenant_id = $1;

-- name: SetTenantReportingPolicy :execrows
-- Replaces the reporting_policy JSONB for a tenant. The admin SetReportingPolicy
-- RPC write path (also used by fixtures to seed required_fields or
-- window_seconds without bypassing the repo layer).
-- Returns rows-affected so the caller can tell a real update from a no-op on a
-- missing tenant.
UPDATE fora.tenants
   SET reporting_policy = $2
 WHERE tenant_id = $1;

-- name: SetTenantActivateNewAgentsByDefault :execrows
-- Flips the per-tenant policy for whether a newly registered agent starts
-- active in the billing system-of-record. Admin / fixture path; the column
-- defaults to TRUE on insert, so this is only needed to opt a tenant out.
-- Mirrors SetTenantAllowBrokerRelay.
-- Returns rows-affected so a call for a missing tenant is a detectable no-op
-- rather than a silent success.
UPDATE fora.tenants
   SET activate_new_agents_by_default = $2
 WHERE tenant_id = $1;

-- name: SetTenantFeeRateBps :execrows
-- Replaces the tenant-level default commission rate (basis points) and the
-- operator note in one write. The admin SetTenantFeeRate RPC write path (also a
-- fixture mutator). Full replace: fee_rate_notes is set to $3, which is NULL
-- when the operator omits it. Returns rows-affected so a call for a missing
-- tenant is a detectable no-op rather than a silent success.
UPDATE fora.tenants
   SET fee_rate_bps = $2,
       fee_rate_notes = $3
 WHERE tenant_id = $1;

-- name: ListTenants :many
-- Every seat of the deployment: for the seat map the Exchange selects a seat
-- from by the request Host, for the catalog import job, which serves every
-- seat, and for the start-up warning about seats left over from before the
-- upgrade. Deliberately not filtered by tenant_id: each of them needs every
-- seat, and the map is read before any seat is selected.
SELECT * FROM fora.tenants ORDER BY tenant_id;

-- name: SetTenantConsoleHostname :execrows
-- Sets the hostname of the seat's publisher console; NULL clears it. Returns
-- rows-affected, so a call for a missing seat is a detectable no-op.
UPDATE fora.tenants
   SET console_hostname = $2
 WHERE tenant_id = $1;

-- name: GetTenantByConsoleHostname :one
-- The seat whose publisher console answers on the hostname given, compared
-- without case. The console's seat lookup is its one caller: that request names
-- the console hostname instead of selecting a seat by its Host, so this read is
-- not filtered by tenant_id.
SELECT * FROM fora.tenants WHERE lower(console_hostname) = lower(@console_hostname::text);

-- name: SetTenantLedgerNamespaceIfUnassigned :execrows
-- Sets the seat's ledger namespace when it has none. The one-time step that
-- gives the current seat of an upgraded deployment the empty namespace is the
-- one writer. A namespace already set is never changed: the seat's ledger ids
-- are derived from it. Returns rows-affected, so a seat that already has a
-- namespace, or a missing seat, is a detectable no-op.
UPDATE fora.tenants
   SET ledger_namespace = $2
 WHERE tenant_id = $1
   AND ledger_namespace IS NULL;

-- name: LockTenantHostname :exec
-- Takes the transaction's advisory lock on one hostname, compared without
-- case. Creating a seat and setting a seat's console hostname take it on every
-- hostname they write, in sorted order, before they check who holds the
-- hostname: two seats then cannot claim one hostname in different columns at
-- the same time, which the two unique indexes alone cannot refuse. The first
-- key is a constant that names this lock class.
SELECT pg_advisory_xact_lock(1936024940, hashtext(lower(@hostname::text)));

-- name: TenantsHoldingHostnames :many
-- The seats other than the one named that hold any of the hostnames as their
-- domain or as their console hostname, compared without case. Deliberately not
-- filtered by tenant_id: a hostname belongs to one seat in the whole
-- deployment.
SELECT tenant_id FROM fora.tenants
 WHERE tenant_id <> @tenant_id::text
   AND (lower(domain) = ANY(@hostnames::text[]) OR lower(console_hostname) = ANY(@hostnames::text[]))
 ORDER BY tenant_id;
