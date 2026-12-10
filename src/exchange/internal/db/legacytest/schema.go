//go:build integration

package legacytest

import (
	"testing"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	exchangedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db"
)

// ExchangeSchema migrates and inspects the Exchange schema of a test database.
var ExchangeSchema = sharedb.SchemaProbe{
	Schema: "fora", Migrations: exchangedb.Migrations,
	Dir: exchangedb.MigrationsDir, Table: exchangedb.MigrationsTable,
}

// Exchange schema versions an upgrade test steps back to with ReAddSchemaBelow.
const (
	// BeforeLedgerNamespace is the schema before fora.tenants.ledger_namespace.
	BeforeLedgerNamespace = 56
	// BeforeRequestClaimsTenant is the schema before
	// fora.transaction_request_claims.tenant_id.
	BeforeRequestClaimsTenant = 57
)

// ReAddSchemaBelow steps the Exchange schema at dsn back to version and up to
// the head again. The columns the later migrations add are dropped and added
// again, so the rows that exist now hold NULL in them, as rows stored before
// those columns do. No production path writes NULL into those columns, so this
// is how a test reaches that state without raw SQL. The per-test database reset
// restores the schema for the next test.
func ReAddSchemaBelow(tb testing.TB, dsn string, version uint) {
	tb.Helper()
	m := ExchangeSchema.Migrator(tb, dsn)
	if err := m.Migrate(version); err != nil {
		tb.Fatalf("migrate the Exchange schema to %d: %v", version, err)
	}
	if err := m.Up(); err != nil {
		tb.Fatalf("migrate the Exchange schema up: %v", err)
	}
}
