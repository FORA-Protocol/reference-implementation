//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/legacytest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The one-time step that gives the current seat its ledger namespace runs inside
// Exchange startup, so it is tested by starting the Exchange. Two databases are
// arranged. An upgraded one: the current seat is stored, the schema is stepped
// back below the namespace column and up again, so the seat row holds NULL as a
// row stored before the column does, and a second seat is created after it. A
// fresh one: an empty database and a boot fixture that declares the current
// seat. Each seat's namespace is read through the tenant read port: no public
// surface reads it.

const (
	ledgerNamespaceStep = "current_seat_ledger_namespace"
	otherTenantID       = "tenant-b"
	otherTenantDomain   = "tenant-b.example"
)

// upgradedDatabase is stepDatabase with the current seat's namespace NULL, as a
// row stored before the column is, and a second seat created after the column.
// The returned pool is opened after the schema change.
func upgradedDatabase(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	dsn, _ := stepDatabase(t)
	pool := reAddSchemaWithOtherSeat(t, dsn, legacytest.BeforeLedgerNamespace)
	if ns := ledgerNamespace(t, pool, stepTenantID); ns != nil {
		t.Fatalf("the current seat's namespace after the column landed = %q, want NULL", *ns)
	}
	return dsn, pool
}

// reAddSchemaWithOtherSeat steps the schema at dsn back to version and up
// again, so the rows stored so far hold NULL in the columns added after
// version, then creates the second seat. It returns a pool opened after the
// schema change.
func reAddSchemaWithOtherSeat(t *testing.T, dsn string, version uint) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	legacytest.ReAddSchemaBelow(t, dsn, version)
	pool := sharedb.OpenForTest(t, ctx, dsn)
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(ctx, tx, repo.NewSeat{
			TenantID: otherTenantID, Domain: otherTenantDomain, Ed25519KeyRef: stepKeyRef, Status: repo.TenantStatusActive,
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed the other seat: %v", err)
	}
	return pool
}

func ledgerNamespace(t *testing.T, pool *pgxpool.Pool, tenantID string) *string {
	t.Helper()
	tenant, err := repo.NewTenantReadRepo(sqlc.New(pool)).ByID(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("read seat %s: %v", tenantID, err)
	}
	return tenant.LedgerNamespace
}

func requireLedgerNamespace(t *testing.T, pool *pgxpool.Pool, tenantID, want string) {
	t.Helper()
	if got := ledgerNamespace(t, pool, tenantID); got == nil || *got != want {
		t.Fatalf("seat %s ledger namespace = %v, want %q", tenantID, got, want)
	}
}

func TestLedgerNamespaceStep_TheFirstStartGivesTheCurrentTenantTheEmptyNamespaceOnce(t *testing.T) {
	dsn, pool := upgradedDatabase(t)
	startExchange(t, stepEnv(t, dsn))
	requireLedgerNamespace(t, pool, stepTenantID, "")
	requireLedgerNamespace(t, pool, otherTenantID, otherTenantID+":")
	if !stepRecorded(t, pool, ledgerNamespaceStep) {
		t.Fatal("the step is not recorded after it ran")
	}

	// Settings the step would refuse: they name two seats. It has run, so a
	// later start skips it.
	t.Setenv("EXCHANGE_DEFAULT_TENANT", otherTenantDomain)
	startExchange(t, restart(t))
	requireLedgerNamespace(t, pool, stepTenantID, "")
	requireLedgerNamespace(t, pool, otherTenantID, otherTenantID+":")
}

func TestLedgerNamespaceStep_SettingsNamingTwoTenantsRefuseTheStartAndWriteNothing(t *testing.T) {
	dsn, pool := upgradedDatabase(t)
	// The current-seat step has run, so it does not refuse first.
	err := sharedb.WithTx(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := repo.NewOneTimeStepRepo().Record(context.Background(), tx, "current_seat")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	stepEnv(t, dsn)
	t.Setenv("EXCHANGE_DEFAULT_TENANT", otherTenantDomain)

	err = startOnce(t)
	if !strings.Contains(err.Error(), "ledger-namespace step") ||
		!strings.Contains(err.Error(), "EXCHANGE_DEFAULT_TENANT") {
		t.Fatalf("run() = %v, want the ledger-namespace step's refusal naming EXCHANGE_DEFAULT_TENANT", err)
	}
	if ns := ledgerNamespace(t, pool, stepTenantID); ns != nil {
		t.Fatalf("a refused start set the current seat's namespace to %q", *ns)
	}
	requireLedgerNamespace(t, pool, otherTenantID, otherTenantID+":")
	if stepRecorded(t, pool, ledgerNamespaceStep) {
		t.Fatal("the step is recorded although it refused")
	}
}

// On a fresh install the boot fixture creates the current seat before the step
// runs, so the seat holds its tenant id and a colon and the step records itself
// with nothing to do.
func TestLedgerNamespaceStep_AFreshBootLeavesTheFixtureTenantOnItsOwnNamespace(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := sharedb.OpenForTest(t, ctx, dsn)
	addr := stepEnv(t, dsn)
	t.Setenv("EXCHANGE_BOOT_FIXTURE_FILE", testfile.Write(t, "fixture.yml", []byte(fixtureSeat)))

	startExchange(t, addr)
	requireLedgerNamespace(t, pool, "seat", "seat:")
	for _, step := range []string{"current_seat", ledgerNamespaceStep} {
		if !stepRecorded(t, pool, step) {
			t.Errorf("the one-time step %s is not recorded after a fresh boot", step)
		}
	}
	tenants, err := repo.NewTenantListRepo(sqlc.New(pool)).ListAll(ctx)
	if err != nil || len(tenants) == 0 {
		t.Fatalf("list seats = %d (%v), want the fixture's seat", len(tenants), err)
	}
	for _, tenant := range tenants {
		if tenant.LedgerNamespace == nil {
			t.Errorf("seat %s has no ledger namespace after a fresh boot", tenant.ID)
		}
	}
}
