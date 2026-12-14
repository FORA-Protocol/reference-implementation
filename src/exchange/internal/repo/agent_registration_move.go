package repo

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
)

// RegistrationOwner names an agent and the seat a Register audit row says it
// registered on.
type RegistrationOwner struct {
	AgentID  string
	TenantID string
}

// RegistrationMoveRepo is the port of the one-time step that moves an older
// deployment's registrations, stored on fora.agents with no seat, to the
// current seat. Both methods run in the step's transaction.
type RegistrationMoveRepo interface {
	// OwnersOnOtherTenants lists the agents a Register audit row records on a
	// seat other than tenantID, once per such seat. The step warns about each.
	//
	// admin:cross_tenant — it reads the audit rows of every other tenant on
	// purpose; its only call site carries the same marker.
	OwnersOnOtherTenants(ctx context.Context, tx pgx.Tx, tenantID string) ([]RegistrationOwner, error)
	// CopyToTenant copies every registration stored on fora.agents to tenantID
	// and returns how many it wrote. A registration that is stored already, on
	// this seat or with the same billing_ref on another seat, is kept as it is
	// and not counted.
	CopyToTenant(ctx context.Context, tx pgx.Tx, tenantID string) (int64, error)
}

// NewRegistrationMoveRepo returns the port. It keeps no querier: every call
// runs in the transaction its caller passes.
func NewRegistrationMoveRepo() RegistrationMoveRepo { return registrationMoveRepo{} }

type registrationMoveRepo struct{}

func (registrationMoveRepo) OwnersOnOtherTenants(
	ctx context.Context, tx pgx.Tx, tenantID string,
) ([]RegistrationOwner, error) {
	rows, err := sqlc.New(tx).ListRegisterAuditOnOtherTenants(ctx, tenantID) // admin:cross_tenant — see the port doc
	if err != nil {
		return nil, fmt.Errorf("list registrations on other seats: %w", err)
	}
	out := make([]RegistrationOwner, 0, len(rows))
	for _, r := range rows {
		out = append(out, RegistrationOwner{AgentID: r.Actor.String, TenantID: r.TenantID})
	}
	return out, nil
}

func (registrationMoveRepo) CopyToTenant(ctx context.Context, tx pgx.Tx, tenantID string) (int64, error) {
	n, err := sqlc.New(tx).CopyAgentRegistrationsToTenant(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("copy registrations to seat %s: %w", tenantID, err)
	}
	return n, nil
}
