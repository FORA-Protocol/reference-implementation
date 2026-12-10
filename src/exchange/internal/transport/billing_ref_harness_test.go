//go:build integration

package transport_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	connect "connectrpc.com/connect"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// defaultCallerBillingRef is the billing_ref the default transport harness
// registers agent-test under (ADR-021 D5). The harness injects a
// deterministic billing_ref generator returning this value, so the account key
// is known at adapter-construction time and the seeded balance can be keyed by
// the ref before Register's EnsureAgentAccount runs. It is deliberately DISTINCT
// from the agent id ("agent-test") so a test asserting the charge landed on the
// ref-keyed account cannot pass by accident against the old agent-id-keyed one.
const defaultCallerBillingRef = "billing-agent-test"

// harnessBillingRefGen returns defaultCallerBillingRef on its first call, which
// is the default caller's registration at bring-up, and a new reference on every
// later call. A billing_ref names one registration in the whole deployment, so
// a second registration (another agent, or the same agent on another seat)
// gets its own, as the production uuid generator gives it.
func harnessBillingRefGen() service.BillingRefGen {
	var n atomic.Int64
	return func() string {
		if i := n.Add(1); i > 1 {
			return fmt.Sprintf("%s-%d", defaultCallerBillingRef, i)
		}
		return defaultCallerBillingRef
	}
}

// registerCaller registers an agent through the public Register RPC — the same
// production path (ADR-021) a real agent takes to mint its billing_ref, create
// its ledger account, and store the ref as its registration on the seat. It returns the minted
// ref without asserting its value; harnesses whose billing_ref generator is a
// plain uuid (no seeded balance to match) use this. The client must sign as the
// agent being registered — Register keys on the verified caller identity, and a
// broker caller is refused.
func registerCaller(t *testing.T, ctx context.Context, client foraconnect.ExchangeServiceClient) string {
	t.Helper()
	return registerCallerAt(t, ctx, client, harnessExchangeDomain)
}

// registerCallerAt is registerCaller for a request addressed to the seat at
// exchange.
func registerCallerAt(
	t *testing.T, ctx context.Context, client foraconnect.ExchangeServiceClient, exchange string,
) string {
	t.Helper()
	resp, err := client.Register(ctx, connect.NewRequest(exchangetest.RegisterRequest(exchange, nil, "")))
	if err != nil {
		t.Fatalf("register caller: %v", err)
	}
	return resp.Msg.GetBillingRef()
}

// registerDefaultCaller registers the harness's default agent and asserts the
// minted ref equals the deterministic generator's value, so a caller that seeded
// the balance under defaultCallerBillingRef can rely on the account key matching.
func registerDefaultCaller(t *testing.T, ctx context.Context, client foraconnect.ExchangeServiceClient) string {
	t.Helper()
	ref := registerCaller(t, ctx, client)
	if ref != defaultCallerBillingRef {
		t.Fatalf("registered billing_ref = %q, want %q (deterministic generator)", ref, defaultCallerBillingRef)
	}
	return ref
}
