//go:build integration

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"net/http"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	rwktestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	sharedtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/signing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
)

// legacyKey is the signing key of a legacy agent: derived from its id, so the
// pinned public key in its seeded row and the key that signs its calls agree.
func legacyKey(agentID string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte(agentID))
	return ed25519.NewKeyFromSeed(seed[:])
}

// statusReader serves the production ExchangeService over the database the
// started Exchange migrated, with the account System of Record over the same
// database's sor schema, and returns a GetAccountStatus call on the current
// seat as each legacy agent. The started Exchange itself resolves agent keys
// only from https directories on the public internet, which this package
// cannot serve; this surface resolves them from the legacy agents' known keys
// and is otherwise the one production mounts.
func statusReader(t *testing.T, pool *pgxpool.Pool) func(agentID string) (*forav1.GetAccountStatusResponse, error) {
	t.Helper()
	inMemory := billing.NewInMemoryAdapter(billing.InMemoryOptions{})
	return statusReaderWith(t, pool, inMemory, []string{billing.DemoCurrency})
}

// statusReaderWith is statusReader with the billing adapter it reads balances
// from, and the currencies that adapter keeps a ledger in.
func statusReaderWith(
	t *testing.T, pool *pgxpool.Pool, ledger billing.Adapter, currencies []string,
) func(agentID string) (*forav1.GetAccountStatusResponse, error) {
	t.Helper()
	callers := map[string]ed25519.PublicKey{}
	for _, a := range legacyAgents() {
		priv := legacyKey(a.row.ID)
		callers[rwktestutil.MustThumbprintPriv(priv)] = priv.Public().(ed25519.PublicKey)
	}
	mux := http.NewServeMux()
	exchangetest.MountTrading(t, mux, exchangetest.TradingDeps{
		Pool: pool, Queries: sqlc.New(pool), Registry: exchangetest.NewRegistry(),
		Manifests: exchangetest.NewManifests(),
		Billing:   ledger,
		Keys:      exchangetest.SharedKeys(t, legacyKey("seat")), KeyStore: signing.NewInMemoryKeyStore(),
		ExchangeDomain: stepTenantDomain, CallerKeys: callers,
		SoR:              sor.NewPostgresAdapter(sharedb.PoolRunner{Pool: pool}),
		LedgerCurrencies: currencies,
	})
	srv := exchangetest.ServePublic(t, sharedtestutil.DiscardLogger(), pool, mux,
		runhttp.PublicSurfaceOptions{}, stepTenantDomain)
	return func(agentID string) (*forav1.GetAccountStatusResponse, error) {
		client := foraconnect.NewExchangeServiceClient(&http.Client{
			Transport: exchangetest.SigningTransport(srv.Client().Transport, agentID, legacyKey(agentID)),
		}, srv.URL, connect.WithGRPC())
		resp, err := client.GetAccountStatus(context.Background(),
			connect.NewRequest(exchangetest.AccountStatusRequest(stepTenantDomain)))
		if err != nil {
			return nil, err
		}
		return resp.Msg, nil
	}
}
