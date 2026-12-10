//go:build integration

package transport_test

import (
	"crypto/ed25519"
	"fmt"
	"math/big"
	"net/http"
	"sync"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// Registration enforces the terms and grants the welcome credit of the seat the
// request's Host selected: the seat's own values where its row sets them, the
// environment's where its row holds NULL. A seat whose own credit fails the
// environment value's checks answers unavailable, and another seat in the same
// process keeps registering. Every leg is a protocol round-trip: Register goes
// in through the RPC and the outcome is read back through GetAccountStatus.
// That the same seats publish these terms is tested by starting the Exchange in
// cmd/server.

const (
	ownSettingsTenant = "seat-own-settings.example"
	badSettingsTenant = "seat-bad-settings.example"
	envCredit         = "2"
	ownCredit         = "7"
)

// seedTenantSettings stores an active seat with the given own settings.
//
// Arranged through the provisioning port: the seat setup command that will
// write these columns does not exist yet, and no public surface writes them.
func seedTenantSettings(t *testing.T, h *registerHarness, tenant repo.NewSeat) {
	t.Helper()
	tenant.TenantID = "t_" + tenant.Domain
	tenant.Ed25519KeyRef = "unused-" + tenant.Domain
	tenant.ActivateNewAgentsByDefault = true
	tenant.Status = repo.TenantStatusActive
	err := sharedb.WithTx(h.ctx, h.pool, func(tx pgx.Tx) error {
		_, _, err := repo.NewSeatProvisionRepo().CreateSeatIfAbsent(h.ctx, tx, tenant)
		return err
	})
	if err != nil {
		t.Fatalf("seed seat %s: %v", tenant.Domain, err)
	}
}

// tenantSettingsExchange starts an Exchange over h's database whose environment
// sets testutil.TermsDigest and a welcome credit of envCredit, and whose seat
// map applies the production settings check. It serves the harness seat (NULL
// columns), ownSettingsTenant (its own digest and credit) and badSettingsTenant (a
// credit with an exponent, which the environment value would fail the boot
// with).
func tenantSettingsExchange(t *testing.T) *registerHarness {
	t.Helper()
	base := newRegisterHarness(t)
	ownURI, ownDigest := "https://"+ownSettingsTenant+"/terms", testutil.RevisedTermsDigest
	seedTenantSettings(t, base, repo.NewSeat{
		Domain: ownSettingsTenant, TermsURI: &ownURI, TermsDigest: &ownDigest,
		DefaultAgentCredits: []byte(`{"` + harnessCurrency + `": "` + ownCredit + `"}`),
	})
	seedTenantSettings(t, base, repo.NewSeat{
		Domain:              badSettingsTenant,
		DefaultAgentCredits: []byte(`{"` + harnessCurrency + `": "1e9"}`),
	})
	envCredits := harnessCredit(t, envCredit)
	settings := service.TenantSettings{
		TermsDigest: testutil.TermsDigest, AgentCredits: envCredits, LedgerCurrencies: []string{harnessCurrency},
	}
	tenants := tenantMapWith(t, base.pool, settings.Check)
	return base.restartedWith(t, func(d *exchangeServerDeps) {
		d.termsDigest = testutil.TermsDigest
		d.defaultAgentCredits = envCredits
		d.tenants = tenants
	})
}

// seatMapWith is a loaded seat map over pool that applies check.
func tenantMapWith(t *testing.T, pool *pgxpool.Pool, check tenantmap.Check) *tenantmap.Map {
	t.Helper()
	tenants := tenantmap.New(repo.NewTenantListRepo(sqlc.New(pool)), clock.System{}, testutil.DiscardLogger(), check)
	if err := tenants.Load(t.Context()); err != nil {
		t.Fatalf("load seats: %v", err)
	}
	return tenants
}

// tenantClient is a client signing as a, addressed to the seat at host.
func tenantClient(h *registerHarness, host string, a *registerAgent) foraconnect.ExchangeServiceClient {
	return foraconnect.NewExchangeServiceClient(
		&http.Client{Transport: newSigningTransport(h.baseTransport, a.id, a.priv)},
		"http://"+host, connect.WithGRPC())
}

// tenantAgent is a fresh agent with a client addressed to the seat at host.
func tenantAgent(t *testing.T, h *registerHarness, host, agentID string) foraconnect.ExchangeServiceClient {
	t.Helper()
	return tenantClient(h, host, newTenantAgent(t, h, agentID))
}

// newTenantAgent is a fresh agent, for a test that addresses it to more than one
// seat.
func newTenantAgent(t *testing.T, h *registerHarness, agentID string) *registerAgent {
	t.Helper()
	return newSignupAgent(t, agentID, h.publishAgent, h.resolver,
		func(string, ed25519.PrivateKey) foraconnect.ExchangeServiceClient { return nil })
}

// registerOn registers on the seat at host naming digest, and on success
// returns the terms digest and the balance the seat's account status reports.
func registerOn(
	h *registerHarness,
	client foraconnect.ExchangeServiceClient,
	host, digest string,
) (string, string, error) {
	_, err := client.Register(h.ctx, connect.NewRequest(exchangetest.RegisterRequest(host, nil, digest)))
	if err != nil {
		return "", "", err
	}
	resp, err := client.GetAccountStatus(h.ctx, connect.NewRequest(exchangetest.AccountStatusRequest(host)))
	if err != nil {
		return "", "", err
	}
	balances := resp.Msg.GetBalances()
	if len(balances) != 1 || balances[0].GetCurrency() != harnessCurrency {
		return "", "", fmt.Errorf("balances = %v, want one in %s", balances, harnessCurrency)
	}
	return resp.Msg.GetTermsDigest(), balances[0].GetAmount(), nil
}

// expectRegistered checks that registering on host with digest succeeds,
// records digest and grants credit.
func expectRegistered(h *registerHarness, client foraconnect.ExchangeServiceClient, host, digest, credit string) error {
	gotDigest, gotBalance, err := registerOn(h, client, host, digest)
	if err != nil {
		return fmt.Errorf("register on %s: %w", host, err)
	}
	if gotDigest != digest || !sameAmount(gotBalance, credit) {
		return fmt.Errorf("%s recorded digest %q balance %s, want %q and %s", host, gotDigest, gotBalance, digest, credit)
	}
	return nil
}

// sameAmount compares two decimal strings by value.
func sameAmount(a, b string) bool {
	x, okA := new(big.Rat).SetString(a)
	y, okB := new(big.Rat).SetString(b)
	return okA && okB && x.Cmp(y) == 0
}

// expectStale checks that registering on host with digest is refused as a
// stale terms digest.
func expectStale(t *testing.T, h *registerHarness, client foraconnect.ExchangeServiceClient, host, digest string) {
	t.Helper()
	_, err := client.Register(h.ctx, connect.NewRequest(exchangetest.RegisterRequest(host, nil, digest)))
	if got := connect.CodeOf(err); got != connect.CodeFailedPrecondition {
		t.Fatalf("register on %s with %q: code = %v (err %v), want FailedPrecondition", host, digest, got, err)
	}
	reason := testutil.SingleErrorDetail(t, err).GetRegistrationFailure().GetReason()
	if reason != forav1.RegistrationFailureReason_REGISTRATION_FAILURE_REASON_TERMS_DIGEST_STALE {
		t.Fatalf("register on %s with %q: reason = %v, want terms digest stale", host, digest, reason)
	}
}

func TestTenantSettings_RegistrationEnforcesTheTenantsOwnTermsAndCredit(t *testing.T) {
	h := tenantSettingsExchange(t)

	t.Run("a seat with NULL columns enforces the environment's terms and grants its credit", func(t *testing.T) {
		client := tenantAgent(t, h, harnessExchangeDomain, "env-seat-agent.example")
		expectStale(t, h, client, harnessExchangeDomain, testutil.RevisedTermsDigest)
		if err := expectRegistered(h, client, harnessExchangeDomain, testutil.TermsDigest, envCredit); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a seat with its own values enforces its terms and grants its credit", func(t *testing.T) {
		client := tenantAgent(t, h, ownSettingsTenant, "own-seat-agent.example")
		// The environment's digest is not accepted in place of the seat's.
		expectStale(t, h, client, ownSettingsTenant, testutil.TermsDigest)
		if err := expectRegistered(h, client, ownSettingsTenant, testutil.RevisedTermsDigest, ownCredit); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a seat with an invalid value is unavailable and another seat still registers", func(t *testing.T) {
		a := newTenantAgent(t, h, "bad-seat-agent.example")
		_, err := tenantClient(h, badSettingsTenant, a).Register(h.ctx,
			connect.NewRequest(exchangetest.RegisterRequest(badSettingsTenant, nil, testutil.TermsDigest)))
		if got := connect.CodeOf(err); got != connect.CodeUnavailable {
			t.Fatalf("register on the invalid seat: code = %v (err %v), want Unavailable", got, err)
		}
		// Nothing was registered, so no credit was granted, the environment's
		// included: the agent has no account.
		_, err = tenantClient(h, harnessExchangeDomain, a).GetAccountStatus(h.ctx,
			connect.NewRequest(exchangetest.AccountStatusRequest(harnessExchangeDomain)))
		if got := connect.CodeOf(err); got != connect.CodeNotFound {
			t.Fatalf("account status after the refusal: code = %v (err %v), want NotFound", got, err)
		}
		client := tenantAgent(t, h, harnessExchangeDomain, "after-bad-seat-agent.example")
		if err := expectRegistered(h, client, harnessExchangeDomain, testutil.TermsDigest, envCredit); err != nil {
			t.Fatal(err)
		}
	})
}

func TestTenantSettings_TwoTenantsRegisterUnderConcurrentRequests(t *testing.T) {
	h := tenantSettingsExchange(t)
	const perTenant = 5
	type job struct {
		client               foraconnect.ExchangeServiceClient
		host, digest, credit string
	}
	jobs := make([]job, 0, 2*perTenant)
	for i := range perTenant {
		jobs = append(jobs,
			job{
				tenantAgent(t, h, harnessExchangeDomain, fmt.Sprintf("env-%d.example", i)),
				harnessExchangeDomain, testutil.TermsDigest, envCredit,
			},
			job{
				tenantAgent(t, h, ownSettingsTenant, fmt.Sprintf("own-%d.example", i)),
				ownSettingsTenant, testutil.RevisedTermsDigest, ownCredit,
			})
	}
	errs := make(chan error, len(jobs))
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Go(func() { errs <- expectRegistered(h, j.client, j.host, j.digest, j.credit) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}
