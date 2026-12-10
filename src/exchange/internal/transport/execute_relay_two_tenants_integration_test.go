//go:build integration

package transport_test

import (
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
)

// Broker relay policy on two tenants of one Exchange. Tenant A allows the
// Broker relay and tenant B does not; each request is judged by the policy of
// the tenant its hostname selects. The Broker is driven in the production
// relay shape: one Broker signature on a request it rebuilt, with the agent
// named by requester.domain and proven by the body acceptances
// (brokerOnlyClientAt). The fixture is newTwoTenantCatalog: both tenants sell
// the same page and the agent is registered and funded with 10.00 on both.

// relayTenants is the catalog pair with tenant A allowing the Broker relay,
// and a Broker client for a tenant's hostname, signing with one Broker key.
type relayTenants struct {
	*twoTenantCatalog
	broker func(host string) foraconnect.ExchangeServiceClient
}

func newRelayTenants(t *testing.T) *relayTenants {
	t.Helper()
	c := newTwoTenantCatalog(t)
	c.h.enableBrokerRelay(t, c.h.tenantID)
	_, brokerPriv := c.h.configuredBrokerKey(t)
	return &relayTenants{twoTenantCatalog: c, broker: func(host string) foraconnect.ExchangeServiceClient {
		return brokerOnlyClientAt(c.h, host, brokerPriv)
	}}
}

// relayedRequest is the request the Broker sends for offer under key: the
// relay requester, the agent's acceptance of the offer over it, and the
// agent's request-level proof. The agent may send the same request directly,
// and the Broker may then replay it.
func (r *relayTenants) relayedRequest(t *testing.T, key string, offer *forav1.Offer) *forav1.TransactionRequest {
	t.Helper()
	return claimedItemRequest(t, r.h.relayAgent(), key, offer)
}

// balance checks the agent's balance on the tenant v through GetAccountStatus.
func (r *relayTenants) balance(t *testing.T, v tenantView, amount string) {
	t.Helper()
	wantBalances(t, r.h.ctx, clientAt(r.h, v.host), v.host, map[string]string{harnessCurrency: amount})
}

// TestTwoTenantsRelay_FreshPurchaseFollowsEachTenantsPolicy relays one
// purchase to each tenant. Tenant A accepts it and charges the agent. Tenant B
// answers OK with its item denied RELAY_NOT_ACCEPTED in the body, and charges
// nothing. A direct purchase on tenant B under the same key with other items
// then succeeds, which shows the denial left no claim on tenant B; tenant B is
// charged for that purchase only. Finally the agent's own signed report for the
// relayed purchase on tenant A is accepted there.
//
// A Broker-signed report is not a positive case here: at the pinned protocol a
// Broker files no report for an agent.
//
// Legs: ExecuteTransaction through the Broker on each tenant's hostname, then
// directly on tenant B's; ReportUsage on tenant A's hostname; GetAccountStatus
// on each tenant's hostname.
func TestTwoTenantsRelay_FreshPurchaseFollowsEachTenantsPolicy(t *testing.T) {
	r := newRelayTenants(t)
	h, a, b := r.h, r.viewA(), r.viewB()
	offerA := offerOn(t, h, clientAt(h, a.host), a.host, r.sharedURI, a.rate)
	offerB := offerOn(t, h, clientAt(h, b.host), b.host, r.sharedURI, b.rate)

	const key = "tx-relayed-to-both-tenants"
	resp, err := r.broker(a.host).ExecuteTransaction(h.ctx, connect.NewRequest(r.relayedRequest(t, key, offerA)))
	if err != nil {
		t.Fatalf("relayed purchase on tenant A: %v", err)
	}
	relayedOnA := singleResultItem(t, resp)
	delivered(t, "relayed purchase on tenant A", relayedOnA)

	refused, err := r.broker(b.host).ExecuteTransaction(h.ctx, connect.NewRequest(r.relayedRequest(t, key, offerB)))
	assertEveryItemRelayRefused(t, refused, err, offerB)
	r.balance(t, a, "9.95")
	r.balance(t, b, "10.00")

	caller := callerVia(h, h.baseTransport, b.host)
	onlyB := offerOn(t, h, caller.client, b.host, r.onlyBURI, b.rate)
	delivered(t, "direct purchase on tenant B under the refused key",
		buyWith(t, h.ctx, caller.client, b.host, claimedItemRequest(t, caller, key, onlyB)))
	r.balance(t, b, "9.93")

	mustAcceptOnA(t, r.twoTenantCatalog, "r-agent-after-relay", relayedOnA)
}

// TestTwoTenantsRelay_ReplayFollowsEachTenantsPolicy has the agent buy the
// same page directly on each tenant under one key. The Broker then replays
// tenant A's purchase at tenant A and is answered the original result, with no
// second charge. It replays tenant B's own purchase at tenant B and gets its
// item denied RELAY_NOT_ACCEPTED in the body, with nothing served from storage,
// and tenant B's balance does not move.
//
// Legs: ExecuteTransaction directly on each tenant's hostname, then through
// the Broker on each; GetAccountStatus on each tenant's hostname.
func TestTwoTenantsRelay_ReplayFollowsEachTenantsPolicy(t *testing.T) {
	r := newRelayTenants(t)
	h, a, b := r.h, r.viewA(), r.viewB()
	const key = "tx-bought-direct-replayed-by-broker"
	reqs := map[string]*forav1.TransactionRequest{}
	direct := map[string]*forav1.TransactionResultItem{}
	for _, v := range []tenantView{a, b} {
		client := clientAt(h, v.host)
		reqs[v.host] = r.relayedRequest(t, key, offerOn(t, h, client, v.host, r.sharedURI, v.rate))
		direct[v.host] = buyWith(t, h.ctx, client, v.host, reqs[v.host])
		delivered(t, "direct purchase on "+v.host, direct[v.host])
	}
	r.balance(t, a, "9.95")
	r.balance(t, b, "9.93")

	sameResult(t, "the Broker's replay at tenant A",
		buyWith(t, h.ctx, r.broker(a.host), a.host, reqs[a.host]), direct[a.host])
	refused, err := r.broker(b.host).ExecuteTransaction(h.ctx, connect.NewRequest(reqs[b.host]))
	assertEveryItemRelayRefused(t, refused, err, reqs[b.host].GetItems()[0].GetOffer())
	r.balance(t, a, "9.95")
	r.balance(t, b, "9.93")
}
