//go:build integration

package db_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
)

// Migration 000056 replaces UNIQUE (uri) on fora.catalog with UNIQUE
// (tenant_id, uri): one site listed on two seats may have its pages stored on
// both. These tests check the constraint and the down migration with direct
// statements, as the other migration tests in this package do: the down
// migration reaches a schema the head-generated queries cannot run on, and the
// transaction row below has no repository port that writes it outside a
// purchase.

const catalogURIPerTenantVersion = 56

const sharedPageURI = "https://shared.publisher.example/articles/one"

// seedSharedSite stores two seats, one publisher, one site listed ACTIVE on both
// seats, and the site's catalog rows: the shared page on seat A, and a second
// page on both seats.
func seedSharedSite(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	insertTenantRow(t, ctx, pool, "t_uri_a")
	insertTenantRow(t, ctx, pool, "t_uri_b")
	stmts := []string{
		`INSERT INTO fora.publishers (publisher_id, display_name) VALUES ('pub_uri', 'Stoa Press')`,
		`INSERT INTO fora.publisher_domains (domain, publisher_id, signing_scheme)
		 VALUES ('shared.publisher.example', 'pub_uri', 'ED25519')`,
		`INSERT INTO fora.publisher_domain_listings (tenant_id, domain, state, terms)
		 SELECT t, 'shared.publisher.example', 'ACTIVE',
		        '{"pricing_model": "free", "permitted_functions": []}'::jsonb
		   FROM unnest(ARRAY['t_uri_a', 't_uri_b']) AS t`,
	}
	for _, s := range stmts {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("seed the shared site: %v", err)
		}
	}
	insertCatalogRow(t, ctx, pool, "t_uri_a", "one", sharedPageURI, `{"amount": "0.10"}`)
	insertCatalogRow(t, ctx, pool, "t_uri_a", "two", "https://shared.publisher.example/articles/two", `{"amount": "0.20"}`)
}

func catalogRowSQL() string {
	return `INSERT INTO fora.catalog
		  (resource_id, tenant_id, uri, uri_prefix, domain, pricing, delivery_method, resource_owner_id)
		VALUES ($1 || ':shared.publisher.example:' || $2, $1, $3, $3, 'shared.publisher.example',
		        $4::jsonb, 'INSTRUCTIONS', 'pub_uri')`
}

func insertCatalogRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenant, contentID, uri, pricing string) {
	t.Helper()
	if _, err := pool.Exec(ctx, catalogRowSQL(), tenant, contentID, uri, pricing); err != nil {
		t.Fatalf("insert catalog row %s/%s: %v", tenant, contentID, err)
	}
}

func TestCatalogURIPerTenantMigration_UniquePerSeatAtHead(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	seedSharedSite(t, ctx, pool)

	// Seat B stores the page seat A already stores, as its own row.
	insertCatalogRow(t, ctx, pool, "t_uri_b", "one", sharedPageURI, `{"amount": "0.30"}`)
	// Seat A cannot store the same page twice, under another resource id.
	_, err := pool.Exec(ctx, catalogRowSQL(), "t_uri_a", "one-again", sharedPageURI, `{}`)
	requireSQLState(t, err, "23505", "a second row for the same URI on seat A")
}

// Rows stored before 000056 come through it unchanged, with the transaction
// that references one of them; the down migration restores UNIQUE (uri) while
// no URI is on two seats, and the rows are still there.
func TestCatalogURIPerTenantMigration_RowsSurviveUpAndDown(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := tenantStatePool(t, ctx, dsn)
	m := schemaProbe.Migrator(t, dsn)
	if err := m.Migrate(catalogURIPerTenantVersion - 1); err != nil {
		t.Fatalf("migrate to version %d: %v", catalogURIPerTenantVersion-1, err)
	}
	seedSharedSite(t, ctx, pool)
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO fora.agents (agent_id, public_key) VALUES ('agent_uri', '\x01'::bytea)`,
	); err != nil {
		t.Fatalf("insert agent: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO fora.transaction_log
		  (transaction_id, idempotency_key, tenant_id, agent_id, resource_id, offer_id,
		   agent_identity_hash, signed_url_hash, expiry, unit_cost, currency)
		VALUES ('tx_uri', 'idem_uri', 't_uri_a', 'agent_uri', 't_uri_a:shared.publisher.example:one',
		        'offer_uri', '\x01'::bytea, sha256('signed url'), now() + interval '1 hour', 0.10, 'USD')`); err != nil {
		t.Fatalf("insert a transaction on seat A's page: %v", err)
	}

	if err := m.Migrate(catalogURIPerTenantVersion); err != nil {
		t.Fatalf("migrate up to version %d with rows: %v", catalogURIPerTenantVersion, err)
	}
	requireRowsIntact(t, ctx, dsn, "after up 000056")

	if err := m.Migrate(catalogURIPerTenantVersion - 1); err != nil {
		t.Fatalf("migrate down to version %d with no URI on two seats: %v", catalogURIPerTenantVersion-1, err)
	}
	requireRowsIntact(t, ctx, dsn, "after down 000056")
	// UNIQUE (uri) is back: seat B can no longer store seat A's page.
	_, err := pool.Exec(ctx, catalogRowSQL(), "t_uri_b", "one", sharedPageURI, `{}`)
	requireSQLState(t, err, "23505", "after down 000056: seat B storing seat A's page")
}

func requireRowsIntact(t *testing.T, ctx context.Context, dsn, when string) {
	t.Helper()
	checks := map[string]string{
		"seat A's two pages with their prices": `SELECT count(*) = 2 FROM fora.catalog
			WHERE tenant_id = 't_uri_a' AND (
			  (resource_id = 't_uri_a:shared.publisher.example:one' AND pricing = '{"amount": "0.10"}'::jsonb AND uri = '` + sharedPageURI + `')
			  OR (resource_id = 't_uri_a:shared.publisher.example:two' AND pricing = '{"amount": "0.20"}'::jsonb))`,
		"both listings": `SELECT count(*) = 2 FROM fora.publisher_domain_listings
			WHERE domain = 'shared.publisher.example' AND state = 'ACTIVE'`,
		"the transaction and its catalog row": `SELECT EXISTS (SELECT 1 FROM fora.transaction_log l
			JOIN fora.catalog c ON c.resource_id = l.resource_id
			WHERE l.transaction_id = 'tx_uri' AND c.tenant_id = 't_uri_a')`,
	}
	for what, q := range checks {
		if !schemaProbe.Exists(t, ctx, dsn, q) {
			t.Errorf("%s: %s are not intact", when, what)
		}
	}
}
