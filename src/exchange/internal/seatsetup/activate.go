package seatsetup

import (
	"context"
	"net/http"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/brokerentry"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/tlstrust"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// activationReason is the status reason activation records.
const activationReason = "fora-seat activate: every check passed"

// parseTenantOnly parses the flags of a subcommand that takes only --tenant.
func parseTenantOnly(name string, args []string, r *runner) (string, error) {
	var tenantID string
	fs := newFlags(name, r.deps.Stderr)
	fs.StringVar(&tenantID, "tenant", "", "the seat's tenant id")
	if err := parseFlags(fs, args); err != nil {
		return "", err
	}
	r.rec.res.TenantID = tenantID
	return tenantID, checkTenantID(tenantID)
}

// checkCheckEnv refuses a run of the step 7 checks without the deployment
// values they compare against. The console's status route is read over TLS
// only: its URL must be https, and its CA file must hold the root its
// certificate chains to. It returns the roots that CA file holds.
func (r *runner) checkCheckEnv() (tlstrust.CARoots, error) {
	for _, v := range [][2]string{
		{"EXCHANGE_DOMAIN", r.env.ExchangeDomain},
		{"CONSOLE_OIDC_ISSUER", r.env.OIDCIssuer},
		{"CONSOLE_STATUS_URL", r.env.StatusURL},
		{"CONSOLE_STATUS_CA_FILE", r.env.StatusCAFile},
	} {
		if v[1] == "" {
			return tlstrust.CARoots{}, inputError("%s is not set", v[0])
		}
	}
	if _, err := runhttp.HTTPSOriginOfSetting("CONSOLE_STATUS_URL", r.env.StatusURL); err != nil {
		return tlstrust.CARoots{}, inputError("%w", err)
	}
	roots, err := tlstrust.CARootsFile(r.env.StatusCAFile)
	if err != nil {
		return tlstrust.CARoots{}, inputError("CONSOLE_STATUS_CA_FILE: %w", err)
	}
	return roots, nil
}

// activate runs steps 7, 8 and 9 of the seat setup: the checks, then pending
// to active, then the Broker entry VERIFIED for an active seat. It never
// changes an active or a suspended seat's status.
func activate(ctx context.Context, r *runner, args []string) error {
	tenantID, err := parseTenantOnly("activate", args, r)
	if err != nil {
		return err
	}
	unlock, err := r.lockSeat(ctx, tenantID)
	if err != nil {
		return err
	}
	defer unlock()
	roots, err := r.checkCheckEnv()
	if err != nil {
		return err
	}
	seat, err := r.readSeat(ctx, tenantID)
	if err != nil {
		return err
	}
	if err := r.runChecks(ctx, seat, r.statusClient(roots)); err != nil {
		return err
	}
	if err := r.rec.step(ctx, "activate", func() (outcome, error) { return r.activateSeat(ctx, &seat) }); err != nil {
		return err
	}
	// The entry follows the seat's state, which repairs an entry an earlier
	// run left behind: VERIFIED for an active seat, BLOCKED for a suspended one.
	return r.rec.step(ctx, "broker_entry", func() (outcome, error) {
		trust := brokerentry.TrustVerified
		if seat.Status != repo.TenantStatusActive {
			trust = brokerentry.TrustBlocked
		}
		return r.setBrokerEntry(ctx, r.entryChange(seat, trust))
	})
}

// runChecks is step 7: every outside check, repeated while the services
// reread the seat (pollChecks), then recorded once: the wait, and each check of
// the last round. The first check that fails stops the run. status is the
// client every read of the console's status route goes through.
func (r *runner) runChecks(ctx context.Context, seat repo.Tenant, status *http.Client) error {
	if seat.ConsoleHostname == "" {
		return inputError("the seat %q has no console hostname: run prepare first", seat.ID)
	}
	var clientID string
	checks := []check{
		{"exchange_certificate", func() (outcome, error) { return r.checkCertificate(ctx, seat.Domain) }},
		{"console_certificate", func() (outcome, error) { return r.checkCertificate(ctx, seat.ConsoleHostname) }},
		{"manifest", func() (outcome, error) { return r.checkManifest(ctx, seat) }},
		{"key_directory", func() (outcome, error) { return r.checkKeyDirectory(ctx, seat) }},
		{"console_status", func() (outcome, error) {
			id, out, err := r.checkConsoleStatus(ctx, seat, status)
			clientID = id
			return out, err
		}},
		{"sign_in", func() (outcome, error) { return r.checkSignIn(ctx, seat, clientID) }},
	}
	wait, got, err := r.pollChecks(ctx, seat, checks)
	if err := r.rec.step(ctx, "wait", func() (outcome, error) { return wait, err }); err != nil {
		return err
	}
	for _, c := range got {
		if err := r.rec.step(ctx, c.name, func() (outcome, error) { return c.out, c.err }); err != nil {
			return err
		}
	}
	return nil
}

// activateSeat is step 8: a pending seat becomes active, and its Broker entry
// VERIFIED in the same transaction. Every check passed in this run, because a
// failed check stops the run before this step.
func (r *runner) activateSeat(ctx context.Context, seat *repo.Tenant) (outcome, error) {
	if seat.Status != repo.TenantStatusPending {
		return kept("the seat is %s: an ordinary run does not change it", seat.Status), nil
	}
	return r.moveSeat(ctx, seat, repo.TenantStatusActive, activationReason, brokerentry.TrustVerified)
}
