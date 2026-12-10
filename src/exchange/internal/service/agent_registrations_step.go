package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// agentRegistrationsStepName is the record the registrations step leaves once
// it has run. The down migration of fora.agent_registrations deletes this
// record with the table, so a rollback and a second upgrade run the step again.
const agentRegistrationsStepName = "agent_registrations_to_current_seat"

// ErrAgentRegistrationsStep is the class of the refusals that are this step's
// own. A refusal to determine the current seat is ErrCurrentTenantStep's.
var ErrAgentRegistrationsStep = errors.New("agent-registrations step refused")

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
}

// RunAgentRegistrationsStep moves the registrations an older deployment kept on
// fora.agents, and the system-of-record accounts it kept without a seat, to the
// current seat (ADR-026 S2). Every such row was written for that seat, because
// the deployment served one. The agent rows are not changed.
//
// The step runs once per deployment and is recorded in the transaction it
// runs in, so a refusal writes nothing to the Exchange's database and a later
// start runs it again. It refuses when the current seat cannot be determined
// (the current-seat step's rules) and when a Register audit row records an
// agent on another seat: such an agent's stored registration cannot be placed
// on a seat with certainty, and the refusal names each one.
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
			if err := refuseOtherOwners(ctx, tx, moves, tenant.ID); err != nil {
				return AgentRegistrationsStepResult{}, err
			}
			res := AgentRegistrationsStepResult{Ran: true, TenantID: tenant.ID}
			var err error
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

// refuseOtherOwners refuses when a Register audit row records an agent on a
// seat other than tenantID, naming every such agent and seat.
func refuseOtherOwners(ctx context.Context, tx pgx.Tx, moves repo.RegistrationMoveRepo, tenantID string) error {
	// admin:cross_tenant — intentional read of every other tenant's Register
	// audit rows; finding them is the purpose of this check.
	owners, err := moves.OwnersOnOtherTenants(ctx, tx, tenantID)
	if err != nil || len(owners) == 0 {
		return err
	}
	named := make([]string, 0, len(owners))
	for _, o := range owners {
		named = append(named, fmt.Sprintf("%s registered on seat %s", o.AgentID, o.TenantID))
	}
	return fmt.Errorf("%w: the current seat is %s, but %s; place these registrations by hand first",
		ErrAgentRegistrationsStep, tenantID, strings.Join(named, ", "))
}
