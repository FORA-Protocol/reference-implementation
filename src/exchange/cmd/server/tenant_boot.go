package main

import (
	"context"
	"fmt"
	"log/slog"
	"math/big"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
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
// is not stored yet, if one is configured, and then runs the one-time
// current-seat step, the one-time step that gives that seat its ledger
// namespace, the one-time step that gives that seat the request claims stored
// without a seat, and the one-time step that moves the registrations to that
// seat, which warns about each agent whose Register audit rows name another
// seat. Last, at every start, it warns about each seat left over from before
// the upgrade (warnLeftoverSeats).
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
	for _, step := range oneTimeSteps(ctx, logger, b, b.seat) {
		ran, attrs, err := step.run(runner)
		if err != nil {
			return nil, fmt.Errorf("%s step: %w", step.name, err)
		}
		if ran {
			logger.Info(step.name+" step ran", attrs...)
		}
	}
	if err := warnLeftoverSeats(ctx, logger, b); err != nil {
		return nil, err
	}
	return credits, nil
}

// warnLeftoverSeats logs one warning for each seat left over from before the
// upgrade (service.LeftoverSeats), with the two ways to suspend it: the seat
// setup command, which also blocks the seat's Broker entry and needs the seat
// directory, and the SQL statement for a deployment without one. It changes
// nothing, so it warns again at every start until the seat is suspended. It
// runs after the one-time steps, so on the first start after the upgrade the
// current seat already has its ledger namespace.
func warnLeftoverSeats(ctx context.Context, logger *slog.Logger, b tenantBoot) error {
	// admin:cross_tenant — every seat is read on purpose (service.LeftoverSeats).
	seats, err := service.LeftoverSeats(ctx, repo.NewTenantListRepo(b.queries), b.seat.ExchangeDomain)
	if err != nil {
		return fmt.Errorf("list the seats left over from before the upgrade: %w", err)
	}
	for _, s := range seats {
		logger.Warn("seat left over from before the upgrade: active with no ledger namespace, "+
			"so it takes no money; suspend it if it is retired",
			"tenant_id", s.ID, "domain", s.Domain,
			"suspend_command", service.SuspendSeatCommand(s.ID),
			"suspend_sql", repo.SuspendSeatSQL(s.ID, service.LeftoverSeatSuspendReason))
	}
	return nil
}

// oneTimeStep is a one-time boot step: the name its error and its log line
// carry, and a call that runs it or skips it when it has run. The call returns
// whether the step ran and the attributes to log when it did, and logs the
// step's own warnings once the step has committed. A refusal stops the boot.
type oneTimeStep struct {
	name string
	run  func(runner db.TxRunner) (ran bool, attrs []any, err error)
}

// oneTimeSteps are the one-time boot steps on the current seat, in the order
// they run: fill the current seat's row, give it the empty ledger namespace
// when it has none, give it the request claims stored without a seat, and move
// the registrations and the system-of-record accounts to it. The last one
// warns on logger about each agent whose Register audit rows name another seat.
func oneTimeSteps(
	ctx context.Context, logger *slog.Logger, b tenantBoot, settings service.CurrentTenantSettings,
) []oneTimeStep {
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
			if err == nil {
				warnOtherTenantAudits(logger, res)
			}
			return res.Ran, []any{
				"tenant_id", res.TenantID,
				"registrations", res.Registrations, "accounts", res.Accounts,
			}, err
		}},
	}
}

// warnOtherTenantAudits logs one warning for each agent and seat that the
// agent-registrations step found in Register audit rows of a seat other than
// the current one. It runs once the step has committed. Each such agent
// registered on that other seat, and the older registrations the step copied
// are on the current seat now.
func warnOtherTenantAudits(logger *slog.Logger, res service.AgentRegistrationsStepResult) {
	for _, o := range res.OtherTenantAudits {
		logger.Warn("agent-registrations step: Register audit rows name another seat for this agent",
			"agent_id", o.AgentID, "audit_tenant_id", o.TenantID, "tenant_id", res.TenantID)
	}
}
