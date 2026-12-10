//go:build integration

package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/legacytest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
	sordb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor/db"
)

// The one-time step that moves an older deployment's registrations and
// system-of-record accounts to the current seat runs inside Exchange startup,
// so it is tested by starting the Exchange over a database in the state an
// older Exchange left: the Exchange schema before fora.agent_registrations, the
// SoR schema before accounts carried a seat, and rows of both written there. The
// SoR database is the same container database under its own schema, as
// stepEnv's EXCHANGE_SOR_DSN names it.
//
// Each migrated agent's billing_ref, terms digest and active flag are read
// through GetAccountStatus, signed as that agent, on the production
// ExchangeService over the same database (statusReader says why it is a second
// server). Two facts have no public read and are read one tier lower: the
// registration time, through the agent repository, and the SoR account's
// details, through the SoR port.

const (
	registrationsStep    = "agent_registrations_to_current_seat"
	beforeRegistrations  = 54 // the Exchange schema before fora.agent_registrations
	beforeAccountTenants = 1  // the SoR schema before accounts carried a seat
)

var (
	exchangeSchema = legacytest.ExchangeSchema
	sorSchema      = sharedb.SchemaProbe{
		Schema: "sor", Migrations: sordb.Migrations,
		Dir: sordb.MigrationsDir, Table: sordb.MigrationsTable,
	}
	termsDigestOne = "sha256:" + strings.Repeat("1", 64)
	firstSeen      = time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC)
	registeredAt   = time.Date(2026, 9, 2, 11, 0, 0, 0, time.UTC)
)

// legacyAgent is one older agent row and what the step must make of it.
type legacyAgent struct {
	row     legacytest.Agent
	audited bool // a Register audit row on the current seat exists
	account *legacytest.Account
}

func legacyAgents() []legacyAgent {
	return []legacyAgent{
		{
			row: legacytest.Agent{
				ID: "paid-one.agents.example", PublicKey: legacyPub("paid-one.agents.example"), BillingRef: "ref-one",
				Digest: &termsDigestOne, RegisteredAt: firstSeen,
			},
			audited: true,
			account: &legacytest.Account{
				BillingRef: "ref-one", Subdomain: "paid-one.agents.example",
				Active: true, LegalEntity: "One Ltd", ExtraJSON: `{"vat_id":"GB1"}`,
			},
		},
		{
			row: legacytest.Agent{
				ID: "paid-two.agents.example", PublicKey: legacyPub("paid-two.agents.example"), BillingRef: "ref-two",
				RegisteredAt: firstSeen,
			},
			account: &legacytest.Account{
				BillingRef: "ref-two", Subdomain: "paid-two.agents.example",
				Active: false, ExtraJSON: `{}`,
			},
		},
		{
			row: legacytest.Agent{
				ID:           "free.agents.example",
				PublicKey:    legacyPub("free.agents.example"),
				RegisteredAt: firstSeen,
			},
		},
	}
}

// legacyDatabase is stepDatabase stepped back to the older schemas and filled
// with legacyAgents. other adds a second seat first.
func legacyDatabase(t *testing.T, other bool) (string, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn, pool := stepDatabase(t)
	if other {
		seedOtherTenant(t, pool)
	}
	if err := exchangeSchema.Migrator(t, dsn).Migrate(beforeRegistrations); err != nil {
		t.Fatalf("migrate the Exchange schema to %d: %v", beforeRegistrations, err)
	}
	if err := sorSchema.Migrator(t, dsn).Migrate(beforeAccountTenants); err != nil {
		t.Fatalf("migrate the SoR schema to %d: %v", beforeAccountTenants, err)
	}
	for _, a := range legacyAgents() {
		legacytest.SeedAgent(t, ctx, pool, a.row)
		if a.audited {
			legacytest.SeedRegisterAudit(t, ctx, pool, a.row.ID, stepTenantID, registeredAt)
		}
		if a.account != nil {
			legacytest.SeedAccount(t, ctx, pool, *a.account)
		}
	}
	return dsn, pool
}

// requireMoved checks the state the step leaves: one registration per agent
// with a billing_ref, on the current seat, with that agent's reference, digest
// and first registration time; the agent rows unchanged; every SoR account on
// the current seat with its flag and details unchanged.
func requireMoved(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	agents := repo.NewAgentRepo(sqlc.New(pool))
	accounts := sor.NewPostgresAdapter(sharedb.PoolRunner{Pool: pool})
	status := statusReader(t, pool)
	for _, a := range legacyAgents() {
		requireStatus(t, a, status)
		got, err := agents.ByIDOnTenant(ctx, stepTenantID, a.row.ID)
		if err != nil {
			t.Fatalf("read %s on the current seat: %v", a.row.ID, err)
		}
		requireRegistration(t, a, got.Registration)
		ref, digest, at := legacytest.AgentColumns(t, ctx, pool, a.row.ID)
		if (a.row.BillingRef == "") != (ref == nil) || !samePtr(digest, a.row.Digest) || !at.Equal(a.row.RegisteredAt) {
			t.Errorf("agent row %s changed: ref %v digest %v at %v", a.row.ID, ref, digest, at)
		}
		if a.account == nil {
			continue
		}
		// A repeat registration on (seat, subdomain) returns the stored account
		// unchanged, so it reads the account the step placed on the seat.
		acct, err := accounts.OnRegister(ctx, sor.OnRegisterRequest{
			TenantID: stepTenantID, BillingRef: "read-back", Subdomain: a.account.Subdomain, Active: !a.account.Active,
		})
		if err != nil || acct.BillingRef != a.account.BillingRef || acct.TenantID != stepTenantID ||
			acct.Active != a.account.Active || acct.Profile.LegalEntity != a.account.LegalEntity {
			t.Errorf("SoR account %s on the current seat = %+v (%v), want it unchanged", a.account.BillingRef, acct, err)
		}
		if a.account.LegalEntity != "" && acct.Extra["vat_id"] != "GB1" {
			t.Errorf("SoR account %s extra = %v, want vat_id kept", a.account.BillingRef, acct.Extra)
		}
	}
}

// requireStatus checks a's account on the current seat through GetAccountStatus:
// NotFound for an agent that never registered, and otherwise its own reference,
// digest and active flag.
func requireStatus(
	t *testing.T, a legacyAgent, status func(string) (*forav1.GetAccountStatusResponse, error),
) {
	t.Helper()
	st, err := status(a.row.ID)
	if a.row.BillingRef == "" {
		if connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("status of %s = %v (%v), want NotFound", a.row.ID, st, err)
		}
		return
	}
	digest := ""
	if a.row.Digest != nil {
		digest = *a.row.Digest
	}
	if err != nil || st.GetBillingRef() != a.row.BillingRef || st.GetTermsDigest() != digest ||
		st.GetActive() != a.account.Active {
		t.Errorf("status of %s = %v (%v), want ref %s digest %q active %v",
			a.row.ID, st, err, a.row.BillingRef, digest, a.account.Active)
	}
}

func requireRegistration(t *testing.T, a legacyAgent, reg *repo.AgentRegistration) {
	t.Helper()
	if a.row.BillingRef == "" {
		if reg != nil {
			t.Errorf("%s had no billing_ref and got a registration: %+v", a.row.ID, reg)
		}
		return
	}
	wantAt := a.row.RegisteredAt
	if a.audited {
		wantAt = registeredAt
	}
	if reg == nil || reg.BillingRef != a.row.BillingRef || !samePtr(reg.AcceptedTermsDigest, a.row.Digest) ||
		!reg.RegisteredAt.Equal(wantAt) {
		t.Errorf(
			"registration of %s = %+v, want ref %s digest %v at %v",
			a.row.ID,
			reg,
			a.row.BillingRef,
			a.row.Digest,
			wantAt,
		)
	}
}

// requireNotMoved checks that a refused or failed step left no registration and
// no record: every legacy agent's status on the current seat is NotFound.
func requireNotMoved(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	status := statusReader(t, pool)
	for _, a := range legacyAgents() {
		if st, err := status(a.row.ID); connect.CodeOf(err) != connect.CodeNotFound {
			t.Errorf("status of %s on the current seat = %v (%v), want NotFound", a.row.ID, st, err)
		}
	}
	if stepRecorded(t, pool, registrationsStep) {
		t.Error("the step is recorded although it did not complete")
	}
}

func samePtr(a, b *string) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

// restart points the Exchange at fresh listen addresses and returns the new
// service address, for a second start in the same test.
func restart(t *testing.T) string {
	t.Helper()
	t.Setenv("EXCHANGE_ADDR", freeAddr(t))
	t.Setenv("ADMIN_ADDR", freeAddr(t))
	return os.Getenv("EXCHANGE_ADDR")
}

func TestAgentRegistrationsStep_TheFirstStartMovesRegistrationsAndASecondSkips(t *testing.T) {
	dsn, pool := legacyDatabase(t, true)
	startExchange(t, stepEnv(t, dsn))
	requireMoved(t, pool)
	if !stepRecorded(t, pool, registrationsStep) {
		t.Fatal("the step is not recorded after it ran")
	}

	// Evidence the step would refuse on: it has run, so a later start skips it.
	legacytest.SeedRegisterAudit(t, context.Background(), pool, "paid-two.agents.example", "t_other", time.Now())
	startExchange(t, restart(t))
	requireMoved(t, pool)
}

func TestAgentRegistrationsStep_ARegistrationOnAnotherTenantRefusesTheStart(t *testing.T) {
	dsn, pool := legacyDatabase(t, true)
	legacytest.SeedRegisterAudit(t, context.Background(), pool, "paid-two.agents.example", "t_other", registeredAt)
	stepEnv(t, dsn)

	err := startOnce(t)
	for _, want := range []string{
		"agent-registrations step", "current seat is " + stepTenantID,
		"paid-two.agents.example registered on seat t_other",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("run() = %v, want a refusal containing %q", err, want)
		}
	}
	requireNotMoved(t, pool)
	requireAccountsUnowned(t, pool)
}

// requireAccountsUnowned checks that every legacy SoR account still has no seat.
func requireAccountsUnowned(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, a := range legacyAgents() {
		if a.account == nil {
			continue
		}
		if tenant := legacytest.AccountTenant(t, context.Background(), pool, a.account.BillingRef); tenant != "" {
			t.Errorf("a refused start gave the SoR account %s seat %q", a.account.BillingRef, tenant)
		}
	}
}

// legacyPub is the public half of legacyKey.
func legacyPub(agentID string) []byte { return legacyKey(agentID).Public().(ed25519.PublicKey) }

func TestAgentRegistrationsStep_AnUndeterminedCurrentTenantRefusesTheStart(t *testing.T) {
	for _, tc := range []struct{ name, setting, value, names string }{
		{"the domain names no seat", "EXCHANGE_DOMAIN", "nobody.example", "names no seat"},
		{"the settings name two seats", "EXCHANGE_DEFAULT_TENANT", "other.example", "EXCHANGE_DEFAULT_TENANT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn, pool := legacyDatabase(t, true)
			// The current-seat, ledger-namespace and request-claims steps have
			// run, so none of them refuses first.
			err := sharedb.WithTx(context.Background(), pool, func(tx pgx.Tx) error {
				for _, step := range []string{"current_seat", ledgerNamespaceStep, requestClaimsStep} {
					if _, err := repo.NewOneTimeStepRepo().Record(context.Background(), tx, step); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			stepEnv(t, dsn)
			t.Setenv(tc.setting, tc.value)
			err = startOnce(t)
			if !strings.Contains(err.Error(), "agent-registrations step") || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("run() = %v, want the step's refusal naming %q", err, tc.names)
			}
			requireNotMoved(t, pool)
			requireAccountsUnowned(t, pool)
		})
	}
}

// failAtCommit runs the step's callback in a real transaction and then fails,
// so the transaction rolls back after the SoR assignment committed.
type failAtCommit struct{ inner sharedb.TxRunner }

var errInjectedCommit = errors.New("injected: the transaction fails after the callback")

func (f failAtCommit) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return f.inner.WithTx(ctx, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errInjectedCommit
	})
}

func TestAgentRegistrationsStep_AStartAfterAFailedTransactionCompletesTheStep(t *testing.T) {
	dsn, pool := legacyDatabase(t, false)
	ctx := context.Background()
	if err := exchangeSchema.Migrator(t, dsn).Up(); err != nil {
		t.Fatal(err)
	}
	if err := sorSchema.Migrator(t, dsn).Up(); err != nil {
		t.Fatal(err)
	}
	_, err := service.RunAgentRegistrationsStep(ctx, failAtCommit{sharedb.PoolRunner{Pool: pool}},
		service.CurrentTenantSettings{ExchangeDomain: stepTenantDomain},
		sor.NewPostgresAdapter(sharedb.PoolRunner{Pool: pool}))
	if !errors.Is(err, errInjectedCommit) {
		t.Fatalf("step with a failing transaction = %v, want the injected failure", err)
	}
	if tenant := legacytest.AccountTenant(t, ctx, pool, "ref-one"); tenant != stepTenantID {
		t.Fatalf("SoR account seat after the failed transaction = %q, want %q (the SoR committed)", tenant, stepTenantID)
	}
	requireNotMoved(t, pool)

	startExchange(t, stepEnv(t, dsn))
	requireMoved(t, pool)
	if !stepRecorded(t, pool, registrationsStep) {
		t.Fatal("the step is not recorded after the next start")
	}
}

func TestAgentRegistrationsStep_ARollbackAndASecondUpgradeRunTheStepAgain(t *testing.T) {
	dsn, pool := legacyDatabase(t, false)
	stepEnv(t, dsn)
	t.Run("first start", func(t *testing.T) {
		startExchange(t, restart(t))
		requireMoved(t, pool)
	})

	if err := exchangeSchema.Migrator(t, dsn).Migrate(beforeRegistrations); err != nil {
		t.Fatalf("roll the Exchange schema back: %v", err)
	}
	if err := sorSchema.Migrator(t, dsn).Migrate(beforeAccountTenants); err != nil {
		t.Fatalf("roll the SoR schema back: %v", err)
	}
	if stepRecorded(t, pool, registrationsStep) {
		t.Fatal("the step's record survived the rollback")
	}

	startExchange(t, restart(t))
	requireMoved(t, pool)
}
