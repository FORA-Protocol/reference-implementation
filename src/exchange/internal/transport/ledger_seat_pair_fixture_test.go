//go:build integration

package transport_test

import (
	"context"
	"testing"

	connect "connectrpc.com/connect"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tbtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/legacytest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
)

// Fixtures for the tests that run two seats of one Exchange on one real
// TigerBeetle cluster and check that each seat keeps its own money.

// unassignLedgerNamespaces gives every seat that exists now a NULL ledger
// namespace, the state an upgraded deployment's rows are in right after the
// migration.
func unassignLedgerNamespaces(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	legacytest.ReAddSchemaBelow(t, pool.Config().ConnString(), legacytest.BeforeLedgerNamespace)
}

// assignLedgerNamespace sets an unassigned seat's ledger namespace through the
// production repository method the one-time boot step uses.
func assignLedgerNamespace(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenantID, namespace string) {
	t.Helper()
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		n, err := repo.NewSeatProvisionRepo().SetTenantLedgerNamespaceIfUnassigned(ctx, tx, tenantID, namespace)
		if err == nil && n != 1 {
			t.Errorf("assign ledger namespace %q to %s: %d rows, want 1", namespace, tenantID, n)
		}
		return err
	})
	if err != nil {
		t.Fatalf("assign ledger namespace %q to %s: %v", namespace, tenantID, err)
	}
}

// upgradeSeatA puts the pair in the shape an upgraded deployment has: seat A,
// the deployment's current seat, keeps the empty namespace the one-time step
// gives it, and seat B holds the namespace its insert would have stored.
func (s *tbSeatPair) upgradeSeatA(t *testing.T) {
	t.Helper()
	h := s.h
	unassignLedgerNamespaces(t, h.pool)
	assignLedgerNamespace(t, h.ctx, h.pool, h.tenantID, "")
	assignLedgerNamespace(t, h.ctx, h.pool, s.tenantB, s.tenantB+":")
}

// tbSeatPair is a servedTenantPair whose Exchange charges on a real
// TigerBeetle cluster in currencies, with the harness caller registered on
// both seats: refA (h.billingRef) on seat A and refB on seat B.
type tbSeatPair struct {
	*servedTenantPair
	salt       string
	adapter    *billing.TigerBeetleAdapter
	currencies []string
	refB       string
}

func newTBSeatPair(t *testing.T, currencies ...string) *tbSeatPair {
	t.Helper()
	salt := sharedTB.Salt(t)
	adapter := newTBAdapterFor(t, salt, currencies...)
	// The account registry is the test's own, so a restarted Exchange
	// (restartExchange) reads the same accounts and could charge again.
	p := newServedTenantPairWith(t, harnessOptions{
		manifests: bothTenantsManifests{}, server: adapter, ledgerCurrencies: currencies,
		sor: sor.NewInMemoryAdapter(),
	})
	refB := registerCallerAt(t, p.h.ctx, clientAt(p.h, tenantBDomain()), tenantBDomain())
	return &tbSeatPair{servedTenantPair: p, salt: salt, adapter: adapter, currencies: currencies, refB: refB}
}

// fund credits ref on seat tenantID with dollars in every billed currency,
// through tbtest under that seat's namespace: the operator's manual credit,
// the only way to seed a ledger balance.
func (s *tbSeatPair) fund(t *testing.T, tenantID, ref, dollars string) {
	t.Helper()
	ns := ledgerSeatOf(t, s.h.ctx, s.h.queries, tenantID).LedgerNamespace
	for _, c := range s.currencies {
		tbtest.LedgerFor(t, tbClient, c).MustFundAgent(t, s.salt, ns, ref, dollars)
	}
}

// balancesVia reads the caller's balances on the seat at host through the
// public GetAccountStatus RPC, keyed by currency.
func balancesVia(
	t *testing.T,
	ctx context.Context,
	client foraconnect.ExchangeServiceClient,
	host string,
) map[string]string {
	t.Helper()
	resp, err := client.GetAccountStatus(ctx, connect.NewRequest(exchangetest.AccountStatusRequest(host)))
	if err != nil {
		t.Fatalf("account status on %s: %v", host, err)
	}
	out := map[string]string{}
	for _, b := range resp.Msg.GetBalances() {
		out[b.GetCurrency()] = b.GetAmount()
	}
	return out
}

// wantBalances checks the balances the seat at host reports against want,
// by value, in every currency of want and in no other.
func wantBalances(
	t *testing.T,
	ctx context.Context,
	client foraconnect.ExchangeServiceClient,
	host string,
	want map[string]string,
) {
	t.Helper()
	got := balancesVia(t, ctx, client, host)
	if len(got) != len(want) {
		t.Fatalf("balances on %s = %v, want %v", host, got, want)
	}
	for currency, amount := range want {
		if !sameAmount(got[currency], amount) {
			t.Errorf("balance on %s in %s = %q, want %s (all: %v)", host, currency, got[currency], amount, got)
		}
	}
}

// inEach is the same amount in every currency of the pair.
func (s *tbSeatPair) inEach(amount string) map[string]string {
	out := map[string]string{}
	for _, c := range s.currencies {
		out[c] = amount
	}
	return out
}
