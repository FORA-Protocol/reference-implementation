//go:build integration

package transport_test

import (
	"math/big"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
)

// pushHarnessOptions is the deployment shape newPushHarnessWith wires:
//   - trustProxyHeaders: the proxied topology (see proxy_trust_integration_test.go).
//   - billing: the adapter; nil is the FreeAdapter, which moves no money.
//   - publisherDomain: the seeded default publisher; empty is a fresh random
//     .example host, so sibling tests never collide on tenants.domain.
//   - defaultAgentCredits: the welcome credit granted at Register; nil grants none.
//   - catalogTxRunnerWrap: decorates the pool runner a catalog push commits in;
//     nil leaves the plain runner.
//   - wrapMux: decorates the mounted routes (exchangeServerDeps.wrapMux).
type pushHarnessOptions struct {
	trustProxyHeaders   bool
	billing             billing.Adapter
	publisherDomain     string
	defaultAgentCredits map[string]*big.Rat
	catalogTxRunnerWrap func(sharedb.TxRunner) sharedb.TxRunner
	wrapMux             func(http.Handler) http.Handler
}

// billingOrFree is the configured adapter, or the FreeAdapter when none is set.
func (o pushHarnessOptions) billingOrFree() billing.Adapter {
	if o.billing == nil {
		return billing.FreeAdapter{}
	}
	return o.billing
}

// catalogTxRunner is the runner a catalog push commits in: the pool runner
// decorated by catalogTxRunnerWrap, or nil, which leaves the harness default.
func (o pushHarnessOptions) catalogTxRunner(pool *pgxpool.Pool) sharedb.TxRunner {
	if o.catalogTxRunnerWrap == nil {
		return nil
	}
	return o.catalogTxRunnerWrap(sharedb.PoolRunner{Pool: pool})
}
