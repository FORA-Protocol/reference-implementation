//go:build integration

package transport_test

import (
	"context"
	"math/big"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/proto"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/legacytest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// A request claim written before the claims carried a seat holds no seat after
// the upgrade. The one-time step gives it the current seat, and from then on a
// retry of that request at the current seat replays the original answer and
// charges nothing. These tests run on the real ledger.
//
// The pre-migration claim is produced without raw SQL. The agent buys through
// the RPC, so production code stores the claim with the seat. The schema is
// then stepped back below the claims' seat column and up again, so the claim
// holds NULL, as a claim stored before the column does. That down-and-up
// migration stands in for a deployment that wrote the claim before the column
// existed. The step then runs as the Exchange boot runs it.
//
// Legs: the purchase and every retry are agent -> ExecuteTransaction RPC ->
// transport -> service -> repository -> database and ledger, a full protocol
// round-trip. The balance is read back through the GetAccountStatus RPC. The
// step's own result (which seat, how many claims) is the production function's
// return value, not a read of the claims table.

// newTBRecordingHarness is a harness on the real ledger whose billing calls go
// through a recordingAdapter, so a test can cancel a purchase at a chosen
// billing call. It funds the caller with dollars and returns the ledger salt
// for a later top-up.
func newTBRecordingHarness(t *testing.T, dollars string) (*testHarness, *recordingAdapter, string) {
	t.Helper()
	salt := sharedTB.Salt(t)
	rec := newRecordingAdapter(newTBAdapterFor(t, salt, e2eTBCurrency))
	h := newTestHarnessWith(t, harnessOptions{server: rec, ledgerCurrencies: []string{e2eTBCurrency}})
	fundTBAgent(t, salt, h.ledgerSeat().LedgerNamespace, h.billingRef, dollars)
	return h, rec, salt
}

// unassignRequestClaims gives every claim that exists now a NULL seat. The
// down migration restores the old key, which succeeds because one seat exists.
func unassignRequestClaims(t *testing.T, h *testHarness) {
	t.Helper()
	legacytest.ReAddSchemaBelow(t, h.pool.Config().ConnString(), legacytest.BeforeRequestClaimsTenant)
}

// runRequestClaimsStep runs the one-time step the Exchange boot runs, with
// settings that name the harness seat, and asserts it gave that seat one claim.
func runRequestClaimsStep(t *testing.T, h *testHarness) {
	t.Helper()
	res, err := service.RunCurrentTenantRequestClaimsStep(h.ctx, sharedb.PoolRunner{Pool: h.pool},
		service.CurrentTenantSettings{ExchangeDomain: harnessExchangeDomain})
	if err != nil {
		t.Fatalf("request-claims step: %v", err)
	}
	if !res.Ran || res.TenantID != h.tenantID || res.Assigned != 1 {
		t.Fatalf("request-claims step = %+v, want it to give seat %s one claim", res, h.tenantID)
	}
}

// availableBalance is the caller's available balance, read through the
// GetAccountStatus RPC.
func availableBalance(t *testing.T, h *testHarness) *big.Rat {
	t.Helper()
	amount := statusBalances(t, h.ctx, h.exchangeClient)[e2eTBCurrency]
	r, ok := new(big.Rat).SetString(amount)
	if !ok {
		t.Fatalf("balance %q is not a decimal", amount)
	}
	return r
}

func requireBalance(t *testing.T, h *testHarness, want *big.Rat, what string) {
	t.Helper()
	if got := availableBalance(t, h); got.Cmp(want) != 0 {
		t.Fatalf("balance %s = %s, want %s", what, got.FloatString(2), want.FloatString(2))
	}
}

// A finalized claim: the original answer is stored on the claim. The request
// has one denied item and one bought item, so the transaction rows alone hold
// only part of the answer and cannot rebuild it. Only the claim, once it has
// the seat, can answer the retry.
func TestLegacyClaimUpgrade_FinalizedClaimReplaysTheOriginalWithoutACharge(t *testing.T) {
	h, _, _ := newTBRecordingHarness(t, "10.00")
	dire := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/upgrade-finalized-dire", "50.00"))
	cheap := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/upgrade-finalized-cheap", "0.05"))
	const idem = "tx-upgrade-finalized"
	original, err := h.exchangeClient.ExecuteTransaction(h.ctx,
		connect.NewRequest(signedExecuteRequest(t, h, idem, dire, cheap)))
	if err != nil {
		t.Fatalf("original purchase: %v", err)
	}
	items := original.Msg.GetItems()
	if len(items) != 2 || items[0].GetDenialReason() == forav1.DenialReason_DENIAL_REASON_UNSPECIFIED ||
		items[1].GetTransactionId() == "" {
		t.Fatalf("original answer = %v, want the first item denied and the second bought", original.Msg)
	}
	balance := availableBalance(t, h)

	unassignRequestClaims(t, h)
	runRequestClaimsStep(t, h)

	retry, err := h.exchangeClient.ExecuteTransaction(h.ctx,
		connect.NewRequest(signedExecuteRequest(t, h, idem, dire, cheap)))
	if err != nil {
		t.Fatalf("retry after the step: %v", err)
	}
	if !proto.Equal(retry.Msg, original.Msg) {
		t.Fatalf("retry answered\n%v\nwant the original\n%v", retry.Msg, original.Msg)
	}
	requireBalance(t, h, balance, "after the retry (no charge)")
}

// A claim without a stored answer whose purchase committed: the original was
// canceled at the ledger's Record, after its transaction row committed and
// before the answer was stored on the claim. After the step the retry is
// answered from the stored row, and nothing is charged.
func TestLegacyClaimUpgrade_UnfinalizedClaimWithRowsReplaysWithoutACharge(t *testing.T) {
	h, rec, _ := newTBRecordingHarness(t, "10.00")
	offer := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/upgrade-rows", "0.05"))
	entered, forwarded := make(chan struct{}), make(chan struct{})
	rec.mu.Lock()
	rec.beforeRecord = func(ctx context.Context) { close(entered); <-ctx.Done() }
	rec.afterRecord = func(context.Context) { close(forwarded) }
	rec.mu.Unlock()

	const idem = "tx-upgrade-rows"
	executeUntilCanceled(t, h, signedExecuteRequest(t, h, idem, offer), entered, forwarded)
	rec.mu.Lock()
	rec.beforeRecord, rec.afterRecord = nil, nil
	rec.mu.Unlock()
	// Read through the repository: no public RPC reads a transaction by its
	// idempotency key.
	committed, err := repo.NewTransactionRepo(h.queries).
		ByTenantAndIdempotencyKey(h.ctx, h.tenantID, derivedTxKey(idem, offer))
	if err != nil {
		t.Fatalf("the original's committed row: %v", err)
	}
	balance := availableBalance(t, h)

	unassignRequestClaims(t, h)
	runRequestClaimsStep(t, h)

	retry, err := executeSingleItem(t, h, idem, offer)
	if err != nil {
		t.Fatalf("retry after the step: %v", err)
	}
	if got := retry.Msg.GetItems()[0].GetTransactionId(); got != committed.TransactionID {
		t.Fatalf("retry transaction_id = %q, want the original %q", got, committed.TransactionID)
	}
	requireBalance(t, h, balance, "after the retry (no charge)")
}

// A claim without a stored answer and without rows: the original was refused
// by the ledger for lack of funds and canceled before its answer was stored.
// After the step the claim belongs to the seat, the agent is funded, and the
// retry executes fresh and is charged once.
func TestLegacyClaimUpgrade_UnfinalizedClaimWithoutRowsExecutesFreshAndChargesOnce(t *testing.T) {
	h, rec, salt := newTBRecordingHarness(t, "10.00")
	offer := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/upgrade-zero", "50.00"))
	entered, forwarded := make(chan struct{}), make(chan struct{})
	rec.mu.Lock()
	rec.beforeAuthorize = func(ctx context.Context) { close(entered); <-ctx.Done() }
	rec.afterAuthorize = func(context.Context) { close(forwarded) }
	rec.mu.Unlock()

	const idem = "tx-upgrade-zero"
	executeUntilCanceled(t, h, signedExecuteRequest(t, h, idem, offer), entered, forwarded)
	rec.mu.Lock()
	rec.beforeAuthorize, rec.afterAuthorize = nil, nil
	rec.mu.Unlock()
	assertNoTransaction(t, h, derivedTxKey(idem, offer))

	unassignRequestClaims(t, h)
	runRequestClaimsStep(t, h)
	// The first funding's transfer id is taken, so the top-up is the welcome
	// credit, a transfer with its own id.
	tbLedger().MustFundAgentWelcome(t, salt, h.ledgerSeat().LedgerNamespace, h.billingRef, "100.00")
	requireBalance(t, h, big.NewRat(110, 1), "before the retry")

	retry, err := executeSingleItem(t, h, idem, offer)
	if err != nil {
		t.Fatalf("retry after the step with zero rows must execute fresh: %v", err)
	}
	if retry.Msg.GetItems()[0].GetRetrievalEndpoint() == "" {
		t.Fatal("fresh retry returned no retrieval endpoint")
	}
	requireBalance(t, h, big.NewRat(60, 1), "after the fresh retry (charged once)")
}
