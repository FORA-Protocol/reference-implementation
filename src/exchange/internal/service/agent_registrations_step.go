package service

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// agentRegistrationsStepName is the record the registrations step leaves once
// it has run. The down migration of fora.agent_registrations deletes this
// record with the table, so a rollback and a second upgrade run the step again.
// The name must not change: an operator who completed the step by hand wrote
// this name into fora.one_time_steps, and a later start must find it there and
// skip the step.
const agentRegistrationsStepName = "agent_registrations_to_current_seat"

// UnownedAccounts assigns the system-of-record accounts that have no seat yet.
// sor.PostgresAdapter implements it; a deployment whose system of record keeps
// nothing between starts has nothing to assign and passes nil.
type UnownedAccounts interface {
	AssignUnownedAccounts(ctx context.Context, tenantID string) (int64, error)
}

// AgentRegistrationsStepResult is what the step wrote when it ran.
type AgentRegistrationsStepResult struct {
	Ran           bool
	TenantID      string
	Registrations int64
	Accounts      int64
	// OtherTenantAudits names each agent whose Register audit rows name a seat
	// other than TenantID, once per such seat. The boot warns about each.
	OtherTenantAudits []repo.RegistrationOwner
}

// RunAgentRegistrationsStep moves the registrations an older deployment kept on
// fora.agents, and the system-of-record accounts it kept without a seat, to the
// current seat (ADR-026 S2). The current seat is the one seat whose ledger
// namespace is empty, so its ledger ids are the ones the older deployment used:
// only there do the moved registrations keep their ledger accounts and
// balances. The agent rows are not changed.
//
// An older deployment recorded each registration under the seat that was its
// default at the time. A Register audit row that names another seat means that
// the agent registered there: while another seat was the default, or on a
// deployment that served several seats before a rollback. The step places that
// agent's older registration on the current seat too, and returns each such
// agent and seat, so the boot can warn about them. A registration that is
// stored already, such as one an operator stored by hand, is kept where it is,
// on another seat too. When the one on another seat carries the agent's own
// billing_ref, which is unique across seats, the agent's older registration
// cannot also go to the current seat, so it is not there.
//
// The step runs once per deployment and is recorded in the transaction it
// runs in, so a failure writes nothing to the Exchange's database and a later
// start runs it again. It refuses only when the current seat cannot be
// determined (the current-seat step's rules).
//
// The system-of-record accounts live in another database, so their assignment
// cannot share the transaction. It runs inside the step, before the record
// commits, and assigns only accounts that have no seat, so a start that fails
// after it simply assigns nothing the next time and then records the step.
//
// Known limit: an account the system of record kept for a registration that
// failed half-way on another seat carries no evidence of that seat, and is
// assigned to the current seat with the others.
func RunAgentRegistrationsStep(
	ctx context.Context, runner db.TxRunner, in CurrentTenantSettings, accounts UnownedAccounts,
) (AgentRegistrationsStepResult, error) {
	return runCurrentTenantStep(ctx, runner, in, agentRegistrationsStepName,
		func(tx pgx.Tx, tenant repo.Tenant) (AgentRegistrationsStepResult, error) {
			moves := repo.NewRegistrationMoveRepo()
			res := AgentRegistrationsStepResult{Ran: true, TenantID: tenant.ID}
			var err error
			// admin:cross_tenant — intentional read of every other seat's
			// Register audit rows; naming them is what the boot's warning needs.
			if res.OtherTenantAudits, err = moves.OwnersOnOtherTenants(ctx, tx, tenant.ID); err != nil {
				return res, err
			}
			if res.Registrations, err = moves.CopyToTenant(ctx, tx, tenant.ID); err != nil {
				return res, err
			}
			if accounts != nil {
				// admin:cross_tenant — the accounts it changes have no tenant yet.
				if res.Accounts, err = accounts.AssignUnownedAccounts(ctx, tenant.ID); err != nil {
					return res, fmt.Errorf("assign system-of-record accounts to seat %s: %w", tenant.ID, err)
				}
			}
			return res, nil
		})
}
