package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// currentTenantStepName is the record the current-seat step leaves once it has
// run.
const currentTenantStepName = "current_seat"

// CurrentTenantSettings are the settings the deployment ran with before an
// Exchange served several seats: the seat they named is the current seat.
type CurrentTenantSettings struct {
	// ExchangeDomain is EXCHANGE_DOMAIN: the seat the catalog was pushed under.
	ExchangeDomain string
	// DefaultTenant is EXCHANGE_DEFAULT_TENANT, a seat domain; empty falls back
	// to ExchangeDomain.
	DefaultTenant string
	// ConsoleHostname is the host of the deployment's publisher console; empty
	// when the deployment runs none.
	ConsoleHostname string
}

// ErrCurrentTenantStep is the class of every refusal of the current-seat step.
var ErrCurrentTenantStep = errors.New("current-seat step refused")

// RunCurrentTenantStep fills the current seat's row once: it sets the seat active
// and gives it the console hostname. Its terms and welcome-credit columns stay
// NULL, so the environment settings still apply to it.
//
// The step runs only once per deployment. It is recorded in the transaction it
// runs in, so a refusal writes nothing and a later start runs it again, and a
// later start after it has run skips it whatever the settings say. It refuses
// when EXCHANGE_DEFAULT_TENANT and EXCHANGE_DOMAIN name different seats, because
// rows were written for both, and when the domain names no seat. It returns
// whether it ran.
func RunCurrentTenantStep(ctx context.Context, runner db.TxRunner, in CurrentTenantSettings) (bool, error) {
	return runCurrentTenantStep(ctx, runner, in, currentTenantStepName,
		func(tx pgx.Tx, tenant repo.Tenant) (bool, error) {
			provision := repo.NewSeatProvisionRepo()
			if _, err := provision.SetTenantStatus(ctx, tx, tenant.ID, repo.TenantStatusActive,
				"the seat this deployment served before one Exchange served several"); err != nil {
				return false, err
			}
			_, err := provision.SetTenantConsoleHostname(ctx, tx, tenant.ID, in.ConsoleHostname)
			return err == nil, err
		})
}

// runCurrentTenantStep is the frame every one-time step on the current seat
// shares. In one transaction it records the step, resolves the current seat
// and calls apply on it. When the step is already recorded it calls nothing and
// returns the zero result. When anything fails the transaction rolls back, so
// nothing is written, the step stays unrecorded, and the zero result is
// returned with the error.
func runCurrentTenantStep[R any](
	ctx context.Context, runner db.TxRunner, in CurrentTenantSettings, step string,
	apply func(tx pgx.Tx, tenant repo.Tenant) (R, error),
) (R, error) {
	var res R
	err := runner.WithTx(ctx, func(tx pgx.Tx) error {
		recorded, err := repo.NewOneTimeStepRepo().Record(ctx, tx, step)
		if err != nil || !recorded {
			return err
		}
		tenant, err := currentTenant(ctx, repo.NewTenantReadRepo(sqlc.New(tx)), in)
		if err != nil {
			return err
		}
		res, err = apply(tx, tenant)
		return err
	})
	if err != nil {
		var zero R
		return zero, err
	}
	return res, nil
}

// currentTenantLedgerNamespaceStepName is the record the ledger-namespace step
// leaves once it has run.
const currentTenantLedgerNamespaceStepName = "current_seat_ledger_namespace"

// LedgerNamespaceStepResult is what the ledger-namespace step did: whether it
// ran, on which seat, and whether it set the namespace or found one set.
type LedgerNamespaceStepResult struct {
	Ran      bool
	TenantID string
	Assigned bool
}

// RunCurrentTenantLedgerNamespaceStep gives the current seat the empty ledger
// namespace, once, when its namespace is NULL. The empty namespace derives the
// ledger ids the deployment used before it served several seats, so the seat
// keeps its balances and holds. A seat that already has a namespace keeps it:
// on a fresh install the boot fixture created the seat with its tenant id and a
// colon, and the step records itself with nothing to do.
//
// It resolves the current seat as RunCurrentTenantStep does and refuses the
// same settings, writing nothing. It has its own record, so a deployment whose
// current-seat step ran before this step existed runs it at its next start.
func RunCurrentTenantLedgerNamespaceStep(
	ctx context.Context, runner db.TxRunner, in CurrentTenantSettings,
) (LedgerNamespaceStepResult, error) {
	return runCurrentTenantStep(ctx, runner, in, currentTenantLedgerNamespaceStepName,
		func(tx pgx.Tx, tenant repo.Tenant) (LedgerNamespaceStepResult, error) {
			n, err := repo.NewSeatProvisionRepo().SetTenantLedgerNamespaceIfUnassigned(ctx, tx, tenant.ID, "")
			return LedgerNamespaceStepResult{Ran: true, TenantID: tenant.ID, Assigned: n == 1}, err
		})
}

// currentTenantRequestClaimsStepName is the record the request-claims step
// leaves once it has run.
const currentTenantRequestClaimsStepName = "current_seat_request_claims"

// RequestClaimsStepResult is what the request-claims step did: whether it ran,
// on which seat, and how many claims it gave that seat.
type RequestClaimsStepResult struct {
	Ran      bool
	TenantID string
	Assigned int64
}

// RunCurrentTenantRequestClaimsStep gives the current seat, once, every request
// claim that has no seat. Such a claim was written before the claims carried a
// seat, when the deployment served only the current seat, so it is that seat's
// claim, and its retries replay at that seat. The Exchange writes the seat on
// every new claim, so after this step no claim without a seat appears. A fresh
// install has no such claims, and the step records itself with nothing to do.
//
// It resolves the current seat as RunCurrentTenantStep does and refuses the
// same settings, writing nothing. It has its own record, so a deployment whose
// other steps ran before this step existed runs it at its next start.
func RunCurrentTenantRequestClaimsStep(
	ctx context.Context, runner db.TxRunner, in CurrentTenantSettings,
) (RequestClaimsStepResult, error) {
	return runCurrentTenantStep(ctx, runner, in, currentTenantRequestClaimsStepName,
		func(tx pgx.Tx, tenant repo.Tenant) (RequestClaimsStepResult, error) {
			n, err := repo.AssignUnownedRequestClaims(ctx, tx, tenant.ID)
			return RequestClaimsStepResult{Ran: true, TenantID: tenant.ID, Assigned: n}, err
		})
}

// currentTenant is the one seat both settings name.
func currentTenant(ctx context.Context, tenants repo.TenantReadRepo, in CurrentTenantSettings) (repo.Tenant, error) {
	tenant, err := tenantByDomain(ctx, tenants, "EXCHANGE_DOMAIN", in.ExchangeDomain)
	if err != nil || in.DefaultTenant == "" || in.DefaultTenant == in.ExchangeDomain {
		return tenant, err
	}
	named, err := tenantByDomain(ctx, tenants, "EXCHANGE_DEFAULT_TENANT", in.DefaultTenant)
	if err != nil {
		return repo.Tenant{}, err
	}
	if named.ID != tenant.ID {
		return repo.Tenant{}, fmt.Errorf("%w: EXCHANGE_DEFAULT_TENANT %q names seat %s and EXCHANGE_DOMAIN %q names seat %s",
			ErrCurrentTenantStep, in.DefaultTenant, named.ID, in.ExchangeDomain, tenant.ID)
	}
	return tenant, nil
}

func tenantByDomain(ctx context.Context, tenants repo.TenantReadRepo, setting, domain string) (repo.Tenant, error) {
	tenant, err := tenants.ByDomain(ctx, domain)
	if errors.Is(err, repo.ErrTenantNotFound) {
		return repo.Tenant{}, fmt.Errorf("%w: %s %q names no seat", ErrCurrentTenantStep, setting, domain)
	}
	return tenant, err
}
