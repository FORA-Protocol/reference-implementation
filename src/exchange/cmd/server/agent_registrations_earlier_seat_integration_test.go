//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	sharedtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tbtest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing/tigerbeetle"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/legacytest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// An older deployment recorded each registration under its default seat of the
// moment, so a deployment whose default seat changed has Register audit rows on
// two seats. The agent-registrations step places every older registration on
// the current seat all the same, because the current seat is the one seat whose
// ledger ids are the older deployment's, and it warns about each agent whose
// rows name another seat. These tests start the Exchange on such a database,
// once with no manual step and once after an operator completed the step by
// hand.

// otherTenantAuditWarning is the line the step logs for each agent whose
// Register audit rows name another seat.
const otherTenantAuditWarning = "agent-registrations step: Register audit rows name another seat for this agent"

func TestAgentRegistrationsStep_AnAgentRegisteredOnAnEarlierDefaultSeatMovesToTheCurrentSeat(t *testing.T) {
	dsn, pool := legacyDatabase(t, true)
	legacytest.SeedRegisterAudit(t, context.Background(), pool, "paid-two.agents.example", "t_other", registeredAt)

	logs := startExchangeLogged(t, stepEnv(t, dsn))
	requireMoved(t, pool)
	if !stepRecorded(t, pool, registrationsStep) {
		t.Fatal("the step is not recorded after it ran")
	}
	requireOtherTenantAuditWarnings(t, logs, map[string]string{"paid-two.agents.example": "t_other"})
}

// The agent keeps its ledger account and balance: its registration on the
// current seat carries its billing_ref, and the current seat derives ledger ids
// in the empty namespace, as the older deployment did. The balance is read
// through GetAccountStatus on a real TigerBeetle ledger, where an account's id
// depends on the seat's namespace.
func TestAgentRegistrationsStep_AnAgentRegisteredOnAnEarlierDefaultSeatKeepsItsBalance(t *testing.T) {
	ledger, client := startTigerBeetle(t)
	salt := ledger.Salt(t)
	dsn, pool := legacyDatabase(t, true)
	legacytest.SeedRegisterAudit(t, context.Background(), pool, "paid-two.agents.example", "t_other", registeredAt)
	// The balance an older Exchange left on the agent's account, in the ids it
	// derived: the empty namespace.
	tbtest.LedgerFor(t, client, billing.DemoCurrency).MustFundAgent(t, salt, "", "ref-two", "7.50")

	startExchange(t, stepEnv(t, dsn))
	status := statusReaderWith(t, pool, tbtest.Adapter(t, client, salt, billing.DemoCurrency),
		[]string{billing.DemoCurrency})
	st, err := status("paid-two.agents.example")
	if err != nil || st.GetBillingRef() != "ref-two" {
		t.Fatalf("status of paid-two.agents.example = %v (%v), want its account ref-two", st, err)
	}
	balances := st.GetBalances()
	if len(balances) != 1 || balances[0].GetCurrency() != billing.DemoCurrency ||
		sharedtestutil.MustRat(t, balances[0].GetAmount()).Cmp(sharedtestutil.MustRat(t, "7.50")) != 0 {
		t.Fatalf("balances of paid-two.agents.example = %v, want 7.50 %s", balances, billing.DemoCurrency)
	}
}

// startTigerBeetle brings up a TigerBeetle cluster and a client for one test.
// It is the only test in this package that needs a ledger, so it owns its
// container; a second such test moves the container into the package's
// TestMain, as the transport package has it.
func startTigerBeetle(t *testing.T) (*sharedtestutil.SharedTigerBeetle, *tigerbeetle.Client) {
	t.Helper()
	ledger, stop, err := sharedtestutil.StartSharedTigerBeetle(context.Background(), sharedtestutil.DiscardLogger())
	if err != nil {
		t.Fatalf("start TigerBeetle: %v", err)
	}
	t.Cleanup(stop)
	client, closeClient, err := tbtest.BootClient(ledger.Address)
	if err != nil {
		t.Fatalf("connect to TigerBeetle: %v", err)
	}
	t.Cleanup(closeClient)
	return ledger, client
}

// The workaround published for the step's earlier refusal stores what the step
// stores and records the step, so a start skips the step and changes nothing.
func TestAgentRegistrationsStep_AStartAfterTheManualWorkaroundChangesNothing(t *testing.T) {
	dsn, pool := legacyDatabaseAtHead(t, true)
	ctx := context.Background()
	legacytest.SeedRegisterAudit(t, ctx, pool, "paid-two.agents.example", "t_other", registeredAt)
	addr := stepEnv(t, dsn)
	runStepsBefore(t, pool, "agent-registrations")
	legacytest.ApplyAgentRegistrationsWorkaround(t, ctx, pool, stepTenantID)
	requireMoved(t, pool)

	logs := startExchangeLogged(t, addr)
	requireMoved(t, pool)
	requireStepSkipped(t, logs)
}

// runStepsBefore runs every one-time step that comes before the step named
// name, through the boot's own list, as a start that stopped at that step had
// run them. The settings are the ones stepEnv gives the Exchange.
func runStepsBefore(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	settings := service.CurrentTenantSettings{
		ExchangeDomain: stepTenantDomain, ConsoleHostname: "console.publisher.example",
	}
	for _, step := range oneTimeSteps(context.Background(), discardLogger(), tenantBoot{}, settings) {
		if step.name == name {
			return
		}
		if _, _, err := step.run(sharedb.PoolRunner{Pool: pool}); err != nil {
			t.Fatalf("%s step: %v", step.name, err)
		}
	}
	t.Fatalf("no one-time step is named %s", name)
}

// requireStepSkipped checks that a start neither ran the agent-registrations
// step nor warned about an agent.
func requireStepSkipped(t *testing.T, logs *sharedtestutil.LogCapture) {
	t.Helper()
	if recs := logs.Records(t, "agent-registrations step ran"); len(recs) != 0 {
		t.Errorf("the step ran again: %v", recs)
	}
	requireOtherTenantAuditWarnings(t, logs, nil)
}

// requireOtherTenantAuditWarnings checks that the start warned once about each
// agent of want, at WARN, naming the seat its Register rows name and the
// current seat, and about no other agent.
func requireOtherTenantAuditWarnings(t *testing.T, logs *sharedtestutil.LogCapture, want map[string]string) {
	t.Helper()
	recs := logs.Records(t, otherTenantAuditWarning)
	if len(recs) != len(want) {
		t.Fatalf("%d warnings about agents, want %d: %v", len(recs), len(want), recs)
	}
	for _, rec := range recs {
		agent, _ := rec["agent_id"].(string)
		seat, ok := want[agent]
		if !ok || rec["level"] != "WARN" || rec["audit_tenant_id"] != seat || rec["tenant_id"] != stepTenantID {
			t.Errorf("warning %v, want one at WARN naming %s on %q and the current seat %s",
				rec, agent, seat, stepTenantID)
		}
	}
}
