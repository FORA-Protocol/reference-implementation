//go:build integration

package repo_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The seats the claims below are made at.
const (
	claimTenantA = "t_claims_a"
	claimTenantB = "t_claims_b"
)

// digest32 returns a 32-byte digest for the given seed, satisfying the
// items_digest CHECK (octet_length = 32) the same way the canonical request-proof digest does.
func digest32(seed string) []byte {
	sum := sha256.Sum256([]byte(seed))
	return sum[:]
}

// TestTransactionRequestClaim_LifecycleContract pins the repository contract the
// service's request-level idempotency depends on: claim, then read the finalized
// response back. It is a persistence round-trip through the production
// TransactionRepo surface (no raw SQL). A claim names its seat through a
// foreign key, so the seat is seeded first.
//
// Two behaviors the service relies on and cannot easily reach through the RPC:
//   - a claimed-but-unfinalized row reads back NIL, which is what makes the
//     service fall through to the per-item reconstruction path (the "legacy
//     NULL claim" case — rows written before the response column existed also
//     read back NIL here);
//   - FinalizeRequest is WRITE-ONCE: the first finalize wins (won=true), a
//     second finalize with a different payload does not overwrite (won=false)
//     and the stored payload is unchanged, so the service returns the winner's
//     response rather than a loser's local variant.
func TestTransactionRequestClaim_LifecycleContract(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	transactions := repo.NewTransactionRepo(sqlc.New(pool))
	seedTenantRow(t, ctx, pool, claimTenantA, claimTenantA+".exchange.example")

	const agentID = "agent-claim-contract"
	const key = "tx-claim-contract"
	digest := digest32("digest-a")

	// First claim wins and is unfinalized: response reads back nil.
	won, stored, err := transactions.ClaimRequest(ctx, claimTenantA, agentID, key, digest)
	if err != nil || !won {
		t.Fatalf("first ClaimRequest: won=%v err=%v, want won=true", won, err)
	}
	if stored != nil {
		t.Fatalf("winning claim returned a stored digest %q, want nil", stored)
	}
	if resp, err := transactions.RequestResponse(ctx, claimTenantA, agentID, key); err != nil || resp != nil {
		t.Fatalf(
			"RequestResponse before finalize = (%v, %v), want (nil, nil) — the legacy/unfinalized fallback signal",
			resp,
			err,
		)
	}

	// A second claim under the same (agent, key) loses and reports the stored digest.
	won, stored, err = transactions.ClaimRequest(ctx, claimTenantA, agentID, key, digest32("digest-b"))
	if err != nil {
		t.Fatalf("second ClaimRequest: %v", err)
	}
	if won {
		t.Fatal("second ClaimRequest won, want lost (the key is already claimed)")
	}
	if !bytes.Equal(stored, digest) {
		t.Fatalf("lost claim returned digest %q, want the first %q", stored, digest)
	}

	assertFinalizeWriteOnce(t, ctx, transactions, agentID, key)
}

// assertFinalizeWriteOnce finalizes an already-claimed request twice with
// different payloads: the first finalize wins and reads back, the second loses
// and leaves the stored payload unchanged.
func assertFinalizeWriteOnce(
	t *testing.T, ctx context.Context, transactions repo.TransactionRepo, agentID, key string,
) {
	t.Helper()
	// First finalize wins; the response reads back.
	payload := []byte("winner-response")
	won, err := transactions.FinalizeRequest(ctx, claimTenantA, agentID, key, payload)
	if err != nil || !won {
		t.Fatalf("first FinalizeRequest: won=%v err=%v, want won=true", won, err)
	}
	if got, err := transactions.RequestResponse(
		ctx,
		claimTenantA,
		agentID,
		key,
	); err != nil ||
		!bytes.Equal(got, payload) {
		t.Fatalf("RequestResponse after finalize = (%q, %v), want the winner payload %q", got, err, payload)
	}

	// Second finalize with a DIFFERENT payload does not overwrite (write-once).
	won, err = transactions.FinalizeRequest(ctx, claimTenantA, agentID, key, []byte("loser-response"))
	if err != nil {
		t.Fatalf("second FinalizeRequest: %v", err)
	}
	if won {
		t.Fatal("second FinalizeRequest won, want lost (write-once)")
	}
	if got, err := transactions.RequestResponse(
		ctx,
		claimTenantA,
		agentID,
		key,
	); err != nil ||
		!bytes.Equal(got, payload) {
		t.Fatalf("RequestResponse after losing finalize = (%q, %v), want the unchanged winner payload %q", got, err, payload)
	}
}

// TestTransactionRequestClaim_ScopedByAgent proves the claim is keyed by
// (tenant_id, agent_id, idempotency_key): two different agents claim the same
// key value independently on one seat, and each reads back its own finalized
// response.
func TestTransactionRequestClaim_ScopedByAgent(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	transactions := repo.NewTransactionRepo(sqlc.New(pool))
	seedTenantRow(t, ctx, pool, claimTenantA, claimTenantA+".exchange.example")

	const key = "tx-shared-key-value"
	for _, agentID := range []string{"agent-x", "agent-y"} {
		won, _, err := transactions.ClaimRequest(ctx, claimTenantA, agentID, key, digest32("d"))
		if err != nil || !won {
			t.Fatalf("ClaimRequest(%s): won=%v err=%v, want won=true (independent per agent)", agentID, won, err)
		}
		won, err = transactions.FinalizeRequest(ctx, claimTenantA, agentID, key, []byte(agentID+"-resp"))
		if err != nil || !won {
			t.Fatalf("FinalizeRequest(%s): won=%v err=%v", agentID, won, err)
		}
	}
	for _, agentID := range []string{"agent-x", "agent-y"} {
		got, err := transactions.RequestResponse(ctx, claimTenantA, agentID, key)
		if err != nil || string(got) != agentID+"-resp" {
			t.Fatalf("RequestResponse(%s) = (%q, %v), want its own response", agentID, got, err)
		}
	}
}

// TestTransactionRequestClaim_ScopedByTenant proves one agent's key is claimed
// per seat: the claim at one seat does not stop the same agent claiming the
// same key at another seat, and each seat reads back only its own digest and
// finalized response. A seat that holds no claim reads back nothing.
func TestTransactionRequestClaim_ScopedByTenant(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t, ctx)
	transactions := repo.NewTransactionRepo(sqlc.New(pool))
	for _, id := range []string{claimTenantA, claimTenantB} {
		seedTenantRow(t, ctx, pool, id, id+".exchange.example")
	}

	const agentID, key = "agent-two-seats", "tx-same-key-two-seats"
	for _, tenantID := range []string{claimTenantA, claimTenantB} {
		won, _, err := transactions.ClaimRequest(ctx, tenantID, agentID, key, digest32(tenantID))
		if err != nil || !won {
			t.Fatalf("ClaimRequest at %s: won=%v err=%v, want won=true (independent per seat)", tenantID, won, err)
		}
	}
	if won, err := transactions.FinalizeRequest(ctx, claimTenantA, agentID, key, []byte("a-resp")); err != nil || !won {
		t.Fatalf("FinalizeRequest at %s: won=%v err=%v", claimTenantA, won, err)
	}
	for tenantID, want := range map[string][]byte{claimTenantA: []byte("a-resp"), claimTenantB: nil} {
		if got, err := transactions.RequestResponse(ctx, tenantID, agentID, key); err != nil || !bytes.Equal(got, want) {
			t.Errorf("RequestResponse at %s = (%q, %v), want %q", tenantID, got, err, want)
		}
		if got, err := transactions.RequestDigest(
			ctx,
			tenantID,
			agentID,
			key,
		); err != nil ||
			!bytes.Equal(got, digest32(tenantID)) {
			t.Errorf("RequestDigest at %s = (%x, %v), want that seat's own digest", tenantID, got, err)
		}
	}
	if got, err := transactions.RequestDigest(ctx, "t_claims_none", agentID, key); err != nil || got != nil {
		t.Errorf("RequestDigest at a seat with no claim = (%x, %v), want (nil, nil)", got, err)
	}
	if _, _, err := transactions.ClaimRequest(ctx, "t_claims_none", agentID, key, digest32("x")); err == nil {
		t.Error("ClaimRequest at a seat that does not exist succeeded, want the foreign key to refuse it")
	}
}
