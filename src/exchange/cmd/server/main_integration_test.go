//go:build integration

package main

import (
	"os"
	"testing"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	exchangedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db"
)

// sharedPG is the package's one migrated Postgres. Every test that starts the
// Exchange resets it to the migrated baseline first, so each start sees a
// database as a fresh deployment's.
var sharedPG *sharedb.SharedPostgres

func TestMain(m *testing.M) {
	os.Exit(testutil.RunIntegrationMain(m, exchangedb.Migrations, exchangedb.MigrationsDir,
		exchangedb.MigrationsTable, func(pg *sharedb.SharedPostgres) { sharedPG = pg }))
}
