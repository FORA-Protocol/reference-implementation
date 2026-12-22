//go:build integration

package transport_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
)

// SoR active-flag gate on the paid path: a registered account the
// operator switched off in the system of record is denied in-body with
// DENIAL_REASON_ACCOUNT_INACTIVE before any money is reserved; free content
// never consults the flag; the flag is read through the production 30-second
// cache, so an operator's change converges within one lifetime and the SoR is
// asked at most once per lifetime per account. A SoR read that fails refuses the
// whole request with unavailable before any money is reserved, and a same-key
// retry of a request that bought nothing is bought once the SoR answers again
// (ADR-021, account-check read-error amendment).

// sorControl decorates the in-memory SoR to model the system of record from
// the OUTSIDE, the way its real backend (a separate database today, a CRM
// later) behaves: tests flip an account's active flag the way the operator
// would, inject read failures (a SoR outage), and count how often the Exchange
// actually asks. The SoR backend is an external dependency, so this adapter
// boundary is the sanctioned place for a controllable fixture.
type sorControl struct {
	inner *sor.InMemoryAdapter

	mu            sync.Mutex
	isActiveCalls int
	isActiveErr   error // non-nil → IsActive fails with this error
}

func newSorControl() *sorControl { return &sorControl{inner: sor.NewInMemoryAdapter()} }

func (c *sorControl) OnRegister(ctx context.Context, req sor.OnRegisterRequest) (sor.Account, error) {
	return c.inner.OnRegister(ctx, req)
}

func (c *sorControl) IsActive(ctx context.Context, billingRef string) (bool, error) {
	c.mu.Lock()
	c.isActiveCalls++
	failErr := c.isActiveErr
	c.mu.Unlock()
	if failErr != nil {
		return false, failErr
	}
	return c.inner.IsActive(ctx, billingRef)
}

// failWith makes every subsequent IsActive return err (nil restores normal
// reads) — the SoR outage switch.
func (c *sorControl) failWith(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.isActiveErr = err
}

// callCount reports how many IsActive reads actually reached the SoR.
func (c *sorControl) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.isActiveCalls
}

// setActive is the operator's out-of-band switch: it changes the flag at the
// source, exactly as an operator edits the account inside the SoR.
func (c *sorControl) setActive(t *testing.T, billingRef string, active bool) {
	t.Helper()
	if err := c.inner.SetActive(context.Background(), billingRef, active); err != nil {
		t.Fatalf("SetActive(%q, %v): %v", billingRef, active, err)
	}
}

// assertPaidItemDeniedNoSideEffects drives one paid item and asserts the full
// deny-before-Authorize post-condition shared by every billing-ref denial case:
// the item is denied in-body with DENIAL_REASON_ACCOUNT_INACTIVE and
// assertStoppedBeforeAuthorize finds that nothing happened on the side.
// caseLabel names the denied case in failure messages.
func assertPaidItemDeniedNoSideEffects(
	t *testing.T, h *testHarness, rec *recordingAdapter, idem string, offer *forav1.Offer, caseLabel string,
) {
	t.Helper()
	resp, err := executeSingleItem(t, h, idem, offer)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_ACCOUNT_INACTIVE)
	assertStoppedBeforeAuthorize(t, h, rec, derivedTxKey(idem, offer), caseLabel)
}

// assertStoppedBeforeAuthorize asserts what a paid item leaves behind when the
// account check stops it before any money is reserved, whether it was denied
// in-body or refused with the whole request: no transaction_log row under
// idempotencyKey (same tier-2 repo read the sibling negative tests use — no
// public transaction-read RPC yet), no balance movement, and no billing hold.
// caseLabel names the stopped case in failure messages.
func assertStoppedBeforeAuthorize(
	t *testing.T, h *testHarness, rec *recordingAdapter, idempotencyKey, caseLabel string,
) {
	t.Helper()
	assertNoTransaction(t, h, idempotencyKey)
	assertBalanceUnchanged(t, h)
	assertNoBillingHold(t, rec, caseLabel)
}

// assertItemSucceeded guards against a silent in-body denial: a denied item
// arrives as HTTP 200 / nil err (see assertItemDenied), so err == nil alone
// does not prove success — only the minted transaction_id does. label names
// the transaction in the failure message.
func assertItemSucceeded(t *testing.T, resp *connect.Response[forav1.TransactionResponse], label string) {
	t.Helper()
	if item := singleResultItem(t, resp); item.GetTransactionId() == "" {
		t.Fatalf("%s was denied in-body (reason=%v); want success", label, item.GetDenialReason())
	}
}

// TestExecuteTransaction_DeactivatedAccountPaidDenied drives a PAID transaction
// from a registered account the operator switched off. The item is denied
// in-body with DENIAL_REASON_ACCOUNT_INACTIVE, no transaction row is
// persisted, the balance is untouched, and Authorize is never reached — the
// gate runs before any money is reserved. The harness wires the SoR without
// the cache, so the operator's change is visible immediately.
func TestExecuteTransaction_DeactivatedAccountPaidDenied(t *testing.T) {
	ctrl := newSorControl()
	h, rec := newRecordingHarnessWith(t, harnessOptions{sor: ctrl})
	seedCatalog(t, h)
	offer := discoverFirst(t, h)[0]

	ctrl.setActive(t, h.billingRef, false)

	assertPaidItemDeniedNoSideEffects(t, h, rec, "tx-deactivated-paid", offer, "a deactivated account")
}

// TestExecuteTransaction_DeactivatedAccountFreeSucceeds proves free content is
// unaffected by deactivation: the free path bypasses billing entirely, so the
// active flag is never consulted and the resource is still served.
func TestExecuteTransaction_DeactivatedAccountFreeSucceeds(t *testing.T) {
	ctrl := newSorControl()
	h, rec := newRecordingHarnessWith(t, harnessOptions{sor: ctrl})
	offer := pushDiscoverTermOffer(t, h, "/articles/free-inactive", seedFreeTerm())

	ctrl.setActive(t, h.billingRef, false)
	readsBefore := ctrl.callCount()

	resp, err := executeOfferRaw(t, h, offer)
	if err != nil {
		t.Fatalf("execute free offer for a deactivated account: %v", err)
	}
	if itemSignedURL(t, resp) == "" {
		t.Error("free path for a deactivated account returned no signed URL")
	}
	// The billing adapter saw nothing AND the SoR was never asked: the free
	// bypass runs before the active-flag gate.
	assertBillingLifecycle(t, rec, false, 0)
	if got := ctrl.callCount(); got != readsBefore {
		t.Errorf("free path read the SoR %d time(s); want 0 (never reaches billing)", got-readsBefore)
	}
}

// TestExecuteTransaction_ActiveFlagCacheLifecycle exercises the gate through
// the PRODUCTION cache wiring (sor.CachingAdapter, default 30s TTL) on a
// deterministic clock:
//
//  1. paid transactions inside one cache lifetime share a single SoR read (the
//     first one reads and caches; the rest are served from the cache);
//  2. the operator's deactivation converges within one lifetime — stale
//     "active" is served until the entry expires, then the account is denied;
//  3. reactivation converges within one more lifetime, with no restart.
func TestExecuteTransaction_ActiveFlagCacheLifecycle(t *testing.T) {
	det := clock.NewDeterministic(time.Now().UTC())
	ctrl := newSorControl()
	cached := sor.NewCachingAdapter(ctrl, sor.DefaultCacheTTL, det)
	h := newTestHarnessWith(t, harnessOptions{clk: det, sor: cached})
	seedCatalog(t, h)
	offer := discoverFirst(t, h)[0]

	// First registration takes the flag straight from OnRegister (no IsActive),
	// so the cache is empty here and the FIRST paid transaction performs the
	// lifetime's single SoR read.
	baseline := ctrl.callCount()

	// Two paid transactions inside the first lifetime cost exactly ONE SoR read
	// between them (AC: at most one read per lifetime per account).
	resp1, err := executeOfferRawWithID(t, h, offer, "tx-cached-1")
	if err != nil {
		t.Fatalf("paid transaction #1 while active: %v", err)
	}
	assertItemSucceeded(t, resp1, "paid transaction #1 while active")
	// The operator switches the account off mid-lifetime; the stale cached
	// "active" is served until the entry expires, so this one still succeeds.
	ctrl.setActive(t, h.billingRef, false)
	resp2, err := executeOfferRawWithID(t, h, offer, "tx-cached-2")
	if err != nil {
		t.Fatalf("paid transaction #2 within the same cache lifetime: %v", err)
	}
	assertItemSucceeded(t, resp2, "paid transaction #2 within the same cache lifetime")
	if got := ctrl.callCount() - baseline; got != 1 {
		t.Errorf("SoR read %d time(s) on the hot path within one cache lifetime; want exactly 1", got)
	}

	// One lifetime later the deactivation is visible: denied, nothing persisted.
	det.Advance(sor.DefaultCacheTTL + time.Second)
	const deniedKey = "tx-deactivated-cached"
	resp, err := executeSingleItem(t, h, deniedKey, offer)
	assertItemDenied(t, resp, err, forav1.DenialReason_DENIAL_REASON_ACCOUNT_INACTIVE)
	assertNoTransaction(t, h, derivedTxKey(deniedKey, offer))

	// The operator switches it back on: one more lifetime later, paid
	// transactions work again — no restart, no cache flush.
	ctrl.setActive(t, h.billingRef, true)
	det.Advance(sor.DefaultCacheTTL + time.Second)
	reResp, err := executeOfferRawWithID(t, h, offer, "tx-reactivated")
	if err != nil {
		t.Fatalf("paid transaction after reactivation: %v", err)
	}
	assertItemSucceeded(t, reResp, "paid transaction after reactivation")
}

// sorOutageCause is the error the SoR returns in the outage tests. Like a real
// database driver's error it names an address, so the tests can prove that the
// operator's log carries it and the caller's reply does not.
const sorOutageCause = "sor is down: dial tcp 10.0.0.9:5432: connection refused"

// sorOutageLeaks are the parts of sorOutageCause that must never reach a caller.
var sorOutageLeaks = []string{"sor is down", "10.0.0.9"}

// assertRefusedAsSorOutage asserts err is the whole-request refusal a failed SoR
// read produces: Connect unavailable, the protocol's code for an outcome the
// caller cannot know, with an ErrorDetail that names the Exchange. Neither the
// message nor the detail carries anything of the SoR's own error.
func assertRefusedAsSorOutage(t *testing.T, err error) {
	t.Helper()
	assertConnectError(t, err, connect.CodeUnavailable, "temporarily unavailable")
	detail := testutil.SingleErrorDetail(t, err)
	assertExchangeDomain(t, detail)
	for _, leak := range sorOutageLeaks {
		if strings.Contains(err.Error(), leak) || strings.Contains(detail.GetMessage(), leak) {
			t.Errorf("the refusal reveals the SoR error (%q): message %q, detail %q",
				leak, err.Error(), detail.GetMessage())
		}
	}
}

// assertSorOutageLogged asserts the operator's record of a failed SoR read: the
// exchange.execute_transaction record with event sor_active_check_failed, at
// WARN, carrying the request_id and the SoR's own error, which the caller's
// reply leaves out.
func assertSorOutageLogged(t *testing.T, logs string) {
	t.Helper()
	line := findLogRecord(t, logs, "exchange.execute_transaction",
		func(rec map[string]any) bool { return rec["event"] == "sor_active_check_failed" })
	if got, _ := line["level"].(string); got != "WARN" {
		t.Errorf("sor_active_check_failed line level = %q, want WARN (line: %v)", got, line)
	}
	if got, _ := line["err"].(string); got != sorOutageCause {
		t.Errorf("sor_active_check_failed line err = %q, want %q (line: %v)", got, sorOutageCause, line)
	}
	if got, _ := line["request_id"].(string); got == "" {
		t.Errorf("sor_active_check_failed line carries no request_id (line: %v)", line)
	}
}

// TestExecuteTransaction_SorErrorFailsClosedThenRetrySucceeds pins the error
// policy for a SoR read that fails (ADR-021, account-check read-error
// amendment). The paid purchase is refused as a whole with unavailable before
// any money is reserved: no transaction row, no hold, no balance movement. The
// reply carries nothing of the SoR's error; the operator's log line does. Once
// the SoR answers again, the same request under the same key is bought and
// charged once. That retry first waits out the bound on a concurrent duplicate,
// about three seconds, because the refused attempt left its request claim
// without a finalized answer.
func TestExecuteTransaction_SorErrorFailsClosedThenRetrySucceeds(t *testing.T) {
	ctrl := newSorControl()
	buf := &safeBuffer{}
	h, rec := newRecordingHarnessWith(t, harnessOptions{
		sor:    ctrl,
		logger: slog.New(slog.NewJSONHandler(buf, nil)),
	})
	seedCatalog(t, h)
	offer := discoverFirst(t, h)[0]
	const key = "tx-sor-down"

	ctrl.failWith(errors.New(sorOutageCause))
	_, err := executeSingleItem(t, h, key, offer)
	assertRefusedAsSorOutage(t, err)
	assertStoppedBeforeAuthorize(t, h, rec, derivedTxKey(key, offer), "a paid item whose account check failed")
	assertSorOutageLogged(t, buf.String())

	ctrl.failWith(nil)
	resp, err := executeSingleItem(t, h, key, offer)
	if err != nil {
		t.Fatalf("same-key retry after the SoR answers again: %v", err)
	}
	assertItemSucceeded(t, resp, "same-key retry after the SoR answers again")
	assertBillingLifecycle(t, rec, true, 1)
	want := mustBillingAmount(t, "9.95", "USD") // 10.00 seed − 0.05 seedCatalog price, charged once
	if got := balanceOf(t, h, h.billingRef); got.Cmp(want.Value) != 0 {
		t.Errorf("balance after the retry = %s, want 9.95", got.FloatString(4))
	}
}

// TestExecuteTransaction_SorErrorAfterABoughtItemAnswersUnavailable pins why the
// refusal is unavailable and not internal. A request's items run one after
// another, so when a later item's account check fails, an earlier item may
// already be bought: here the free item comes first and never reads the SoR.
// The protocol reads unavailable as "the outcome is unknown, retry with the
// same key"; any other code would tell the caller that nothing was bought. What
// that retry answers is not pinned here.
func TestExecuteTransaction_SorErrorAfterABoughtItemAnswersUnavailable(t *testing.T) {
	ctrl := newSorControl()
	h, rec := newRecordingHarnessWith(t, harnessOptions{sor: ctrl})
	paid, free := seedFreePaidUSD(t, h)
	const key = "tx-sor-down-after-free"
	c := h.defaultCaller()

	ctrl.failWith(errors.New(sorOutageCause))
	_, err := executeItems(t, h, key, signedItem(t, c, key, free), signedItem(t, c, key, paid))
	assertRefusedAsSorOutage(t, err)
	assertTransactionLogged(t, h.ctx, h, derivedTxKey(key, free))
	assertStoppedBeforeAuthorize(t, h, rec, derivedTxKey(key, paid),
		"a paid item whose account check failed after a free item")
}

// TestExecuteTransaction_SorAccountMissingDenied pins the definitive half of
// the error policy: an account the SoR definitively does not know (a registered
// agents row pointing at a ref the SoR lost) is denied like an inactive one —
// a definitive answer is not an outage, so it is never answered with the
// retryable unavailable.
func TestExecuteTransaction_SorAccountMissingDenied(t *testing.T) {
	ctrl := newSorControl()
	h, rec := newRecordingHarnessWith(t, harnessOptions{sor: ctrl})
	seedCatalog(t, h)
	offer := discoverFirst(t, h)[0]

	ctrl.failWith(sor.ErrAccountNotFound)

	assertPaidItemDeniedNoSideEffects(t, h, rec, "tx-sor-missing", offer, "a SoR-unknown account")
}
