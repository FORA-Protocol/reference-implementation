//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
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

// The one-time step that gives the current seat the request claims stored
// without a seat runs inside Exchange startup, so it is tested by starting the
// Exchange. The upgraded database is arranged without raw SQL: the current
// seat's claims are taken through the repository, then the schema is stepped
// back below the claims' seat column and up again, so those claims hold NULL as
// claims stored before the column do. A second seat and its own claim are
// created after that. Each claim is read through the repository's digest read,
// which matches on the seat: no public surface reads a claim by seat.

const (
	requestClaimsStep   = "current_seat_request_claims"
	claimsAgent         = "agent.agents.example"
	legacyClaimKey      = "tx-legacy-1"
	legacyClaimKeyFinal = "tx-legacy-2"
	otherTenantClaimKey = "tx-other-seat"
)

func claimDigest(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}

// upgradedClaimsDatabase is stepDatabase with two claims of the current seat
// stored without a seat, one of them finalized, and a claim of a second seat
// created after the column. The returned pool is opened after the schema
// change.
func upgradedClaimsDatabase(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn, before := stepDatabase(t)
	claims := repo.NewTransactionRepo(sqlc.New(before))
	for _, key := range []string{legacyClaimKey, legacyClaimKeyFinal} {
		if won, _, err := claims.ClaimRequest(ctx, stepTenantID, claimsAgent, key, claimDigest(key)); err != nil || !won {
			t.Fatalf("claim %s: won=%v err=%v", key, won, err)
		}
	}
	if won, err := claims.FinalizeRequest(
		ctx,
		stepTenantID,
		claimsAgent,
		legacyClaimKeyFinal,
		[]byte("stored"),
	); err != nil ||
		!won {
		t.Fatalf("finalize %s: won=%v err=%v", legacyClaimKeyFinal, won, err)
	}

	pool := reAddSchemaWithOtherSeat(t, dsn, legacytest.BeforeRequestClaimsTenant)
	claims = repo.NewTransactionRepo(sqlc.New(pool))
	if won, _, err := claims.ClaimRequest(ctx, otherTenantID, claimsAgent, otherTenantClaimKey,
		claimDigest(otherTenantClaimKey)); err != nil || !won {
		t.Fatalf("claim on the other seat: won=%v err=%v", won, err)
	}
	requireNoClaim(t, pool, stepTenantID, legacyClaimKey)
	return dsn, pool
}

// requireClaim asserts tenantID holds the claim key with its own digest.
func requireClaim(t *testing.T, pool *pgxpool.Pool, tenantID, key string) {
	t.Helper()
	got, err := repo.NewTransactionRepo(sqlc.New(pool)).RequestDigest(context.Background(), tenantID, claimsAgent, key)
	if err != nil || !bytes.Equal(got, claimDigest(key)) {
		t.Fatalf("claim %s on seat %s = (%x, %v), want its digest", key, tenantID, got, err)
	}
}

// requireNoClaim asserts tenantID holds no claim under key.
func requireNoClaim(t *testing.T, pool *pgxpool.Pool, tenantID, key string) {
	t.Helper()
	got, err := repo.NewTransactionRepo(sqlc.New(pool)).RequestDigest(context.Background(), tenantID, claimsAgent, key)
	if err != nil || got != nil {
		t.Fatalf("claim %s on seat %s = (%x, %v), want none", key, tenantID, got, err)
	}
}

func TestRequestClaimsStep_TheFirstStartGivesTheCurrentTenantItsClaimsOnce(t *testing.T) {
	dsn, pool := upgradedClaimsDatabase(t)
	startExchange(t, stepEnv(t, dsn))
	requireClaim(t, pool, stepTenantID, legacyClaimKey)
	requireClaim(t, pool, stepTenantID, legacyClaimKeyFinal)
	stored, err := repo.NewTransactionRepo(sqlc.New(pool)).
		RequestResponse(context.Background(), stepTenantID, claimsAgent, legacyClaimKeyFinal)
	if err != nil || string(stored) != "stored" {
		t.Fatalf("the finalized claim's response after the step = (%q, %v), want it unchanged", stored, err)
	}
	requireClaim(t, pool, otherTenantID, otherTenantClaimKey)
	requireNoClaim(t, pool, stepTenantID, otherTenantClaimKey)
	if !stepRecorded(t, pool, requestClaimsStep) {
		t.Fatal("the step is not recorded after it ran")
	}

	// Settings the step would refuse: they name two seats. It has run, so a
	// later start skips it and moves nothing to the other seat.
	t.Setenv("EXCHANGE_DEFAULT_TENANT", otherTenantDomain)
	startExchange(t, restart(t))
	requireClaim(t, pool, stepTenantID, legacyClaimKey)
	requireNoClaim(t, pool, otherTenantID, legacyClaimKey)
}

func TestRequestClaimsStep_SettingsNamingTwoTenantsRefuseTheStartAndWriteNothing(t *testing.T) {
	dsn, pool := upgradedClaimsDatabase(t)
	// The steps before this one have run, so they do not refuse first.
	err := sharedb.WithTx(context.Background(), pool, func(tx pgx.Tx) error {
		for _, step := range []string{"current_seat", ledgerNamespaceStep} {
			if _, err := repo.NewOneTimeStepRepo().Record(context.Background(), tx, step); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stepEnv(t, dsn)
	t.Setenv("EXCHANGE_DEFAULT_TENANT", otherTenantDomain)

	err = startOnce(t)
	if !strings.Contains(err.Error(), "request-claims step") || !strings.Contains(err.Error(), "EXCHANGE_DEFAULT_TENANT") {
		t.Fatalf("run() = %v, want the request-claims step's refusal naming EXCHANGE_DEFAULT_TENANT", err)
	}
	for _, tenantID := range []string{stepTenantID, otherTenantID} {
		requireNoClaim(t, pool, tenantID, legacyClaimKey)
	}
	requireClaim(t, pool, otherTenantID, otherTenantClaimKey)
	if stepRecorded(t, pool, requestClaimsStep) {
		t.Fatal("the step is recorded although it refused")
	}
}

// On a fresh install there is no claim without a seat, so the step records
// itself with nothing to do and the boot succeeds.
func TestRequestClaimsStep_AFreshBootRecordsTheStepWithNothingToDo(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)
	pool := sharedb.OpenForTest(t, ctx, dsn)
	addr := stepEnv(t, dsn)
	t.Setenv("EXCHANGE_BOOT_FIXTURE_FILE", testfile.Write(t, "fixture.yml", []byte(fixtureSeat)))

	startExchange(t, addr)
	if !stepRecorded(t, pool, requestClaimsStep) {
		t.Fatal("the request-claims step is not recorded after a fresh boot")
	}
}
