package main

import (
	"context"
	"fmt"
	"log/slog"
	"math/big"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// tenantBoot is what the tenant boot step acts on.
type tenantBoot struct {
	pool    *pgxpool.Pool
	queries *sqlc.Queries
	// keys are the signing keys this Exchange holds; the boot fixture's seats
	// must name an Ed25519 key among them.
	keys service.BootKeys
	// ledgerCurrencies are the currencies the selected billing backend bills in.
	ledgerCurrencies []string
	// fixture is the boot fixture's plan, nil when none is configured.
	fixture *service.BootPlan
	// accounts is the Postgres system of record, whose accounts without a seat
	// the registrations step assigns; nil when the SoR keeps nothing between
	// starts.
	accounts service.UnownedAccounts
	// seat is what the one-time steps resolve the current seat from
	// (bootSettings.seat).
	seat service.CurrentTenantSettings
}

// bootTenantConfig runs the tenant boot steps, in this order. It parses the
// EXCHANGE_DEFAULT_AGENT_CREDIT configuration (unset means no grant), whose
// malformed values fail boot. It then creates what the boot fixture declares and
// is not stored yet, if one is configured, and finally runs the one-time
// current-seat step, the one-time step that gives that seat its ledger
// namespace, the one-time step that gives that seat the request claims stored
// without a seat, and the one-time step that moves the registrations to that
// seat.
// Credits come first so a bad credit setting stops the boot before the fixture
// writes anything; the steps come after the fixture, so a deployment whose
// fixture declares its seat finds it there. The parsed credits are returned for
// ExchangeConfig.DefaultAgentCredits; nothing is written to the seat, so the
// credit applies whenever the seat is created.
//
// A welcome credit configured in a currency the billing backend does not bill in
// fails boot: the grant would be rejected by the billing gate at the first
// Register, so the operator hears about it at startup instead of from a failing
// registration.
func bootTenantConfig(ctx context.Context, logger *slog.Logger, b tenantBoot) (map[string]*big.Rat, error) {
	credits, err := loadDefaultAgentCredits(logger, b.ledgerCurrencies)
	if err != nil {
		return nil, err
	}
	if err := applyBootFixture(ctx, logger, b); err != nil {
		return nil, err
	}
	runner := db.PoolRunner{Pool: b.pool}
	for _, step := range oneTimeSteps(ctx, b, b.seat) {
		ran, attrs, err := step.run(runner)
		if err != nil {
			return nil, fmt.Errorf("%s step: %w", step.name, err)
		}
		if ran {
			logger.Info(step.name+" step ran", attrs...)
		}
	}
	return credits, nil
}

// oneTimeStep is a one-time boot step: the name its error and its log line
// carry, and a call that runs it or skips it when it has run. The call returns
// whether the step ran and the attributes to log when it did. A refusal stops
// the boot.
type oneTimeStep struct {
	name string
	run  func(runner db.TxRunner) (ran bool, attrs []any, err error)
}

// oneTimeSteps are the one-time boot steps on the current seat, in the order
// they run: fill the current seat's row, give it the empty ledger namespace
// when it has none, give it the request claims stored without a seat, and move
// the registrations and the system-of-record accounts to it.
func oneTimeSteps(ctx context.Context, b tenantBoot, settings service.CurrentTenantSettings) []oneTimeStep {
	return []oneTimeStep{
		{"current-seat", func(r db.TxRunner) (bool, []any, error) {
			ran, err := service.RunCurrentTenantStep(ctx, r, settings)
			return ran, []any{
				"exchange_domain", settings.ExchangeDomain,
				"console_hostname", settings.ConsoleHostname,
			}, err
		}},
		{"ledger-namespace", func(r db.TxRunner) (bool, []any, error) {
			res, err := service.RunCurrentTenantLedgerNamespaceStep(ctx, r, settings)
			return res.Ran, []any{"tenant_id", res.TenantID, "empty_namespace_assigned", res.Assigned}, err
		}},
		{"request-claims", func(r db.TxRunner) (bool, []any, error) {
			res, err := service.RunCurrentTenantRequestClaimsStep(ctx, r, settings)
			return res.Ran, []any{"tenant_id", res.TenantID, "claims", res.Assigned}, err
		}},
		{"agent-registrations", func(r db.TxRunner) (bool, []any, error) {
			res, err := service.RunAgentRegistrationsStep(ctx, r, settings, b.accounts)
			return res.Ran, []any{
				"tenant_id", res.TenantID,
				"registrations", res.Registrations, "accounts", res.Accounts,
			}, err
		}},
	}
}
