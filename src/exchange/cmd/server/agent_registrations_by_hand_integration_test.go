//go:build integration

package main

import (
	"context"
	"testing"

	connect "connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	sharedtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// A registration an operator stored by hand before the agent-registrations step
// ran is kept as it is, and the step copies every other one. A stored
// registration collides with the copy on the primary key when it is the
// agent's registration on the current seat, and on the table-wide billing_ref
// index when it carries the billing_ref the copy writes, on any seat. One
// subtest collides on both, one on the primary key alone and one on the
// billing_ref index alone, so a conflict target on either constraint stops the
// start in one of them. As in the step's other tests, a registration's seat
// and time are read through the agent repository: GetAccountStatus answers
// only for the seat a request selects, and carries no time. Only the absence
// of a registration on the current seat is read through it.

func TestAgentRegistrationsStep_RegistrationsStoredByHandDoNotStopTheStep(t *testing.T) {
	paidOne, paidTwo := legacyAgents()[0], legacyAgents()[1]
	for _, tc := range []struct {
		name string
		// stored is the agent whose registration is stored by hand, on seat
		// under billingRef; copied is the other agent with a billing_ref,
		// which the copy places on the current seat.
		stored, copied   legacyAgent
		seat, billingRef string
	}{
		{"on the current seat, with the same billing_ref", paidOne, paidTwo, stepTenantID, paidOne.row.BillingRef},
		{"on the current seat, with another billing_ref", paidOne, paidTwo, stepTenantID, "ref-by-hand"},
		{"on another seat, with the same billing_ref", paidTwo, paidOne, "t_other", paidTwo.row.BillingRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onOtherSeat := tc.seat != stepTenantID
			dsn, pool := legacyDatabaseAtHead(t, onOtherSeat)
			stored := storeRegistrationByHand(t, pool, tc.seat, tc.stored.row.ID, tc.billingRef)
			logs := startExchangeLogged(t, stepEnv(t, dsn))
			requireRegistrationsCopied(t, pool, logs, 1)
			requireStoredRegistration(t, pool, stored)
			requireRegistration(t, tc.copied, registrationOn(t, pool, stepTenantID, tc.copied.row.ID))
			if !onOtherSeat {
				return
			}
			// Its billing_ref is taken on the other seat, so the copy left it
			// off the current seat.
			if st, err := statusReader(t, pool)(tc.stored.row.ID); connect.CodeOf(err) != connect.CodeNotFound {
				t.Errorf("status of %s on the current seat = %v (%v), want NotFound", tc.stored.row.ID, st, err)
			}
		})
	}
}

// storeRegistrationByHand stores a registration of agentID on tenantID with
// billingRef, the row an operator's INSERT leaves before the step runs. It goes
// through the agent repository's registration write, one tier below the
// protocol: no public surface stores a registration under a billing_ref the
// caller picks. The time is the column default and the terms digest is unset,
// so the row differs from the one the copy would write.
func storeRegistrationByHand(
	t *testing.T, pool *pgxpool.Pool, tenantID, agentID, billingRef string,
) repo.AgentRegistration {
	t.Helper()
	ctx := context.Background()
	var stored repo.AgentRegistration
	err := sharedb.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		stored, _, err = repo.NewAgentRepo(sqlc.New(tx)).CreateRegistrationIfAbsent(ctx, tx,
			repo.AgentRegistration{TenantID: tenantID, AgentID: agentID, BillingRef: billingRef})
		return err
	})
	if err != nil {
		t.Fatalf("store the registration of %s on %s: %v", agentID, tenantID, err)
	}
	return stored
}

// registrationOn is agentID's registration on tenantID, nil when it has none
// there.
func registrationOn(t *testing.T, pool *pgxpool.Pool, tenantID, agentID string) *repo.AgentRegistration {
	t.Helper()
	got, err := repo.NewAgentRepo(sqlc.New(pool)).ByIDOnTenant(context.Background(), tenantID, agentID)
	if err != nil {
		t.Fatalf("read %s on %s: %v", agentID, tenantID, err)
	}
	return got.Registration
}

// requireStoredRegistration checks that the registration stored by hand is still
// on its seat, unchanged.
func requireStoredRegistration(t *testing.T, pool *pgxpool.Pool, stored repo.AgentRegistration) {
	t.Helper()
	got := registrationOn(t, pool, stored.TenantID, stored.AgentID)
	if got == nil || got.BillingRef != stored.BillingRef ||
		!samePtr(got.AcceptedTermsDigest, stored.AcceptedTermsDigest) || !got.RegisteredAt.Equal(stored.RegisteredAt) {
		t.Errorf("registration stored by hand on %s = %+v, want it unchanged: %+v", stored.TenantID, got, stored)
	}
}

// requireRegistrationsCopied checks that the step ran once in the start logs
// captured, wrote n registrations, and is recorded.
func requireRegistrationsCopied(t *testing.T, pool *pgxpool.Pool, logs *sharedtestutil.LogCapture, n int) {
	t.Helper()
	rec := logs.AssertLoggedOnce(t, "agent-registrations step ran", "INFO")
	if got, ok := rec["registrations"].(float64); !ok || got != float64(n) {
		t.Errorf("the step wrote %v registrations, want %d", rec["registrations"], n)
	}
	if !stepRecorded(t, pool, registrationsStep) {
		t.Error("the step is not recorded after it ran")
	}
}
