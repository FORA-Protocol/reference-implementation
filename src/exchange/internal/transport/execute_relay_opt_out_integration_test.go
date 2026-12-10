//go:build integration

package transport_test

import (
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The relay opt-out of a seat that does not accept purchases a Broker relays
// (tenants.allow_broker_relay = false).
//
// The pinned protocol (github.com/FORA-Protocol/protocol, fora.proto,
// DENIAL_REASON_RELAY_NOT_ACCEPTED) decides the opt-out per item, by each offer's
// provider, and answers it in the body: never as a refusal of the whole
// sub-request, and never as ErrorDetail.transaction_denial. Every item of a
// request resolves within the seat the request selected, so the seat's flag
// decides every item. The Exchange also keeps the request's admission rule: a
// relay the seat refuses is decided before anything is billed, takes no
// idempotency claim, and is answered from no stored response.
//
// Round-trip honesty: every leg drives the public ExecuteTransaction RPC and
// reads its answer back from it. The absence of a transaction is read through
// the production repository (assertNoTransaction: no RPC reads a transaction
// row back yet) and the balance through the billing adapter the Exchange
// charges.

// relayRefusalLines are the audit lines that record an item the seat refused as
// a relay: one exchange.execute_transaction line per refused item.
func relayRefusalLines(t *testing.T, logs *testutil.LogCapture) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, rec := range logs.Records(t, "exchange.execute_transaction") {
		if rec["kind"] == "relay_not_accepted" {
			out = append(out, rec)
		}
	}
	return out
}

// TestExecuteRelayOptOut_EveryItemDeniedInTheBodyAndNothingStored relays three
// purchases in one request, in the shape the production Broker sends (one Broker
// signature over a request it rebuilt). The seat answers OK with every item
// denied RELAY_NOT_ACCEPTED in request order, writes one audit line per refused
// item and charges nothing. The Broker's exact retry is decided again the same
// way, because nothing was stored to replay. The agent's direct request under
// the same key with a different item set is then bought, which shows the refused
// relay reserved no claim: a claim would refuse it already_exists.
func TestExecuteRelayOptOut_EveryItemDeniedInTheBodyAndNothingStored(t *testing.T) {
	logs, logger := testutil.NewLogCapture()
	h := newTestHarnessWith(t, harnessOptions{logger: logger})
	// allow_broker_relay defaults to FALSE.
	offers := []*forav1.Offer{
		discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-1", "0.05")),
		discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-2", "0.05")),
		discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-3", "0.05")),
	}
	broker := h.brokerOnlyClient(t)
	const key = "tx-relay-opt-out-batch"

	resp, err := executeBrokerRelayOffers(t, h, broker, key, offers...)
	assertEveryItemRelayRefused(t, resp, err, offers...)
	lines := relayRefusalLines(t, logs)
	if len(lines) != len(offers) {
		t.Fatalf("relay refusal audit lines = %d, want one per refused item (%d): %v", len(lines), len(offers), lines)
	}
	for _, line := range lines {
		if line["outcome"] != "REJECTED_AUTHZ" || line["caller_kind"] != "broker" || line["tenant_id"] != h.tenantID {
			t.Errorf("relay refusal audit line = %v, want REJECTED_AUTHZ by the broker on seat %s", line, h.tenantID)
		}
	}
	for _, offer := range offers {
		assertNoTransaction(t, h, derivedTxKey(key, offer))
	}
	assertBalanceUnchanged(t, h)

	retry, err := executeBrokerRelayOffers(t, h, broker, key, offers...)
	assertEveryItemRelayRefused(t, retry, err, offers...)
	assertBalanceUnchanged(t, h)

	other := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-direct", "0.05"))
	direct, err := executeSingleItem(t, h, key, other)
	if err != nil {
		t.Fatalf("the agent's direct request under the refused relay's key must be fresh, not AlreadyExists: %v", err)
	}
	delivered(t, "direct purchase under the refused relay's key", singleResultItem(t, direct))
}

// TestExecuteRelayOptOut_UnprovenRelayIsNotServedTheLegacyReplay covers a request
// from an older client: each item carries its acceptance, and the request
// carries no request-level proof, so the Exchange proves the agent's key through
// an item and answers a retry from the stored per-item rows. The agent buys
// directly first. The Broker then sends that exact request to the seat, which
// refuses relays: the item is denied RELAY_NOT_ACCEPTED in the body and the
// stored delivery URL is not served. The agent's own retry still gets its
// original.
func TestExecuteRelayOptOut_UnprovenRelayIsNotServedTheLegacyReplay(t *testing.T) {
	h := newTestHarness(t)
	// allow_broker_relay defaults to FALSE.
	offer := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-unproven", "0.05"))
	const key = "tx-relay-opt-out-unproven"
	agent := h.relayAgent()
	req := requestFor(agent, key, signedItem(t, agent, key, offer))

	first, err := agent.client.ExecuteTransaction(h.ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("direct original: %v", err)
	}
	original := singleResultItem(t, first)
	delivered(t, "direct original", original)

	relayed, err := h.brokerOnlyClient(t).ExecuteTransaction(h.ctx, connect.NewRequest(req))
	assertEveryItemRelayRefused(t, relayed, err, offer)
	assertBalanceThrough(t, h.ctx, h.billing, h.account(t, h.billingRef), "9.95")

	retry, err := agent.client.ExecuteTransaction(h.ctx, connect.NewRequest(req))
	if err != nil {
		t.Fatalf("the agent's direct retry: %v", err)
	}
	sameResult(t, "the agent's direct retry", singleResultItem(t, retry), original)
}

// TestExecuteRelayOptOut_UntraceableItemRefusesTheWholeRequestInEitherOrder pins
// the order of the two admission checks for a relayed request at a seat that
// refuses relays. An item the Exchange cannot trace to the seat (here an offer
// re-signed onto a path the catalog does not hold) refuses the whole request as
// PERMISSION_DENIED with no transaction_denial, whatever its position: every item
// is traced before the seat's relay policy is applied. Nothing is sold.
func TestExecuteRelayOptOut_UntraceableItemRefusesTheWholeRequestInEitherOrder(t *testing.T) {
	for _, tc := range []struct {
		name             string
		untraceableFirst bool
	}{
		{name: "traceable item first"},
		{name: "untraceable item first", untraceableFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHarness(t)
			// allow_broker_relay defaults to FALSE.
			traceable := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-traceable", "0.05"))
			other := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-other", "0.05"))
			untraceable := missingResourceOffer(t, h, other, "/articles/opt-out-gone")
			offers := []*forav1.Offer{traceable, untraceable}
			if tc.untraceableFirst {
				offers = []*forav1.Offer{untraceable, traceable}
			}
			const key = "tx-relay-opt-out-untraceable"

			resp, err := executeBrokerRelayOffers(t, h, h.brokerOnlyClient(t), key, offers...)
			if err == nil {
				t.Fatalf("a relayed request with an untraceable item was answered: %v", resp.Msg)
			}
			assertConnectCode(t, err, connect.CodePermissionDenied)
			if denial := testutil.SingleErrorDetail(t, err).GetTransactionDenial(); denial != nil {
				t.Fatalf("the refusal carries transaction_denial %v; an untraceable item decides no reason", denial)
			}
			for _, offer := range offers {
				assertNoTransaction(t, h, derivedTxKey(key, offer))
			}
			assertBalanceUnchanged(t, h)
		})
	}
}

// TestExecuteRelayOptOut_SuspendedSeatRefusesAsItsOwnState relays a purchase to
// a seat that refuses relays and is suspended. A refused relay is answered from
// no stored response, so it is always new business, and a seat that takes no new
// business refuses it whole with its own state, failed_precondition, as it
// refuses every new purchase. Nothing is sold.
func TestExecuteRelayOptOut_SuspendedSeatRefusesAsItsOwnState(t *testing.T) {
	h := newTestHarness(t)
	// allow_broker_relay defaults to FALSE.
	offer := discoverOffer(t, h, seedResourceWithRate(t, h, "/articles/opt-out-suspended", "0.05"))
	setTenantStatus(t, h, repo.TenantStatusSuspended)
	const key = "tx-relay-opt-out-suspended"

	resp, err := executeBrokerRelay(t, h, h.brokerOnlyClient(t), key, offer)
	if err == nil {
		t.Fatalf("a suspended seat answered a relayed purchase: %v", resp.Msg)
	}
	assertTenantRefusal(t, h, err, kindTenantSuspended)
	assertNoTransaction(t, h, derivedTxKey(key, offer))
	assertBalanceUnchanged(t, h)
}

// TestExecuteRelayOptOut_GatedItemWithoutAcceptanceKeepsItsDelegationDenial
// relays a subscription-gated item that carries no acceptance beside a public
// item, to a seat that refuses relays. The gated item is denied
// DELEGATION_INVALID, which it would get on any route, because a gated item
// needs an acceptance whoever sends it. The public item is denied
// RELAY_NOT_ACCEPTED. Both answers are in the body, and nothing is sold.
func TestExecuteRelayOptOut_GatedItemWithoutAcceptanceKeepsItsDelegationDenial(t *testing.T) {
	d := newExecuteDelegation(t)
	h := d.h
	h.setBrokerRelay(t, h.tenantID, false)
	stripped, public := d.gatedOffer(t), discoverOffer(t, h, d.pubURI)
	const key = "tx-relay-opt-out-gated"

	resp, err := h.brokerOnlyClient(t).ExecuteTransaction(h.ctx, connect.NewRequest(d.request(t,
		h.relayRequester(), testutil.MintDelegation(t, d.chain()), key,
		gatedItem{stripped, false}, gatedItem{public, true})))
	if err != nil {
		t.Fatalf("the relayed batch must be answered per item in the body: %v", err)
	}
	items := resp.Msg.GetItems()
	want := []forav1.DenialReason{
		forav1.DenialReason_DENIAL_REASON_DELEGATION_INVALID,
		forav1.DenialReason_DENIAL_REASON_RELAY_NOT_ACCEPTED,
	}
	if len(items) != len(want) {
		t.Fatalf("items = %d, want %d", len(items), len(want))
	}
	for i, item := range items {
		if got := item.GetDenialReason(); got != want[i] || item.GetRetrievalEndpoint() != "" {
			t.Errorf("item %d = %v, want %v and no delivery URL", i, item, want[i])
		}
	}
	assertNoTransaction(t, h, derivedTxKey(key, stripped))
	assertNoTransaction(t, h, derivedTxKey(key, public))
}
