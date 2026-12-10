package seatsetup

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/brokerentry"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// dnsLookupTimeout bounds each hostname's lookup.
const dnsLookupTimeout = 5 * time.Second

// prepareInput is what prepare is asked to set up.
type prepareInput struct {
	tenantID          string
	domain            string
	consoleHostname   string
	publicAddresses   addrList
	allowBrokerRelay  bool
	activateNewAgents bool
	termsURI          string
	termsDigest       string
	defaultCredits    string
	brokerExchangeID  string
}

func parsePrepare(args []string, r *runner) (prepareInput, error) {
	var in prepareInput
	fs := newFlags("prepare", r.deps.Stderr)
	fs.StringVar(&in.tenantID, "tenant", "", "the seat's tenant id")
	fs.StringVar(&in.domain, "domain", "", "the seat's Exchange hostname")
	fs.StringVar(&in.consoleHostname, "console-hostname", "", "the seat's publisher console hostname")
	fs.Var(&in.publicAddresses, "public-address", "a public address of the platform (repeatable)")
	fs.BoolVar(&in.allowBrokerRelay, "allow-broker-relay", false, "a new seat accepts broker-relayed reports")
	fs.BoolVar(&in.activateNewAgents, "activate-new-agents", false, "a new seat's agents start active")
	fs.StringVar(&in.termsURI, "terms-uri", "", "a new seat's own terms document")
	fs.StringVar(&in.termsDigest, "terms-digest", "", "the digest of a new seat's own terms document")
	fs.StringVar(&in.defaultCredits, "default-credits", "", "a new seat's welcome credit, a JSON object")
	fs.StringVar(&in.brokerExchangeID, "broker-exchange-id", "", "the seat's id in the Broker's registry")
	if err := parseFlags(fs, args); err != nil {
		return in, err
	}
	in.domain, in.consoleHostname = strings.ToLower(in.domain), strings.ToLower(in.consoleHostname)
	r.rec.res.TenantID, r.rec.res.Domain, r.rec.res.ConsoleHostname = in.tenantID, in.domain, in.consoleHostname
	r.rec.res.CurrentSeat = r.isCurrent(in.domain)
	return in, in.check(r)
}

func (in prepareInput) check(r *runner) error {
	if r.env.ExchangeDomain == "" {
		return inputError("EXCHANGE_DOMAIN is not set")
	}
	if err := checkTenantID(in.tenantID); err != nil {
		return err
	}
	if err := checkHostname("--domain", in.domain); err != nil {
		return err
	}
	if err := checkHostname("--console-hostname", in.consoleHostname); err != nil {
		return err
	}
	if in.domain == in.consoleHostname {
		return inputError("--domain and --console-hostname must differ")
	}
	if len(in.publicAddresses) == 0 {
		return inputError("--public-address is required")
	}
	if in.defaultCredits != "" {
		if err := checkCredits(in.defaultCredits); err != nil {
			return err
		}
	}
	if r.isCurrent(in.domain) && in.brokerExchangeID == "" {
		return inputError("--domain is the current seat's: --broker-exchange-id is required, " +
			"the id the Broker already knows the current seat under")
	}
	return nil
}

// newSeat is the seat row prepare creates when the tenant id is not stored. It
// names no key yet: the key file step creates the key and names it.
func (in prepareInput) newSeat() repo.NewSeat {
	opt := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	var credits []byte
	if in.defaultCredits != "" {
		credits = []byte(in.defaultCredits)
	}
	return repo.NewSeat{
		TenantID: in.tenantID, Domain: in.domain, ConsoleHostname: in.consoleHostname,
		Status: repo.TenantStatusPending, AllowBrokerRelay: in.allowBrokerRelay,
		ActivateNewAgentsByDefault: in.activateNewAgents,
		TermsURI:                   opt(in.termsURI), TermsDigest: opt(in.termsDigest), DefaultAgentCredits: credits,
	}
}

// prepare runs steps 1, 2, 3, 4a and 6 of the seat setup.
func prepare(ctx context.Context, r *runner, args []string) error {
	in, err := parsePrepare(args, r)
	if err != nil {
		return err
	}
	unlock, err := r.lockSeat(ctx, in.tenantID)
	if err != nil {
		return err
	}
	defer unlock()
	var seat repo.Tenant
	steps := []struct {
		name string
		fn   func() (outcome, error)
	}{
		{"seat_row", func() (outcome, error) {
			stored, out, err := r.seatRow(ctx, in)
			seat = stored
			return out, err
		}},
		{"key_file", func() (outcome, error) { return r.keyFile(ctx, &seat) }},
		{"dns", func() (outcome, error) { return r.checkDNS(ctx, in) }},
		{"proxy_file", func() (outcome, error) { return r.proxyFile(seat) }},
		{"broker_entry", func() (outcome, error) {
			newID := in.brokerExchangeID
			if newID == "" {
				newID = seat.ID
			}
			// A new entry follows the seat's state: an active seat (the current
			// seat on its first run) already serves, and BLOCKED would stop the
			// Broker routing to it until activate passes.
			trust := brokerentry.TrustBlocked
			if seat.Status == repo.TenantStatusActive {
				trust = brokerentry.TrustVerified
			}
			return r.setBrokerEntry(ctx, entryChange{
				domain: seat.Domain, trust: trust, newID: newID, onlyIfAbsent: true,
			})
		}},
	}
	for _, s := range steps {
		if err := r.rec.step(ctx, s.name, s.fn); err != nil {
			return err
		}
	}
	return nil
}

// seatRow is step 1: it creates the seat pending, or finds it, and refuses
// input that conflicts with the stored seat. A refusal leaves the row as it
// was, because the transaction rolls back.
func (r *runner) seatRow(ctx context.Context, in prepareInput) (repo.Tenant, outcome, error) {
	var stored repo.Tenant
	var out outcome
	err := r.inTx(ctx, func(tx pgx.Tx) error {
		t, created, err := r.seats().CreateSeatIfAbsent(ctx, tx, in.newSeat())
		if errors.Is(err, repo.ErrSeatDomainTaken) || errors.Is(err, repo.ErrTenantIDNotLedgerSafe) {
			return inputError("%w", err)
		}
		if err != nil {
			return failure("create the seat: %w", err)
		}
		stored = t
		switch {
		case created:
			out = done("created the seat %s", t.Status)
		case !sameHost(t.Domain, in.domain):
			return inputError("the seat %q is stored with the domain %q, not %q", t.ID, t.Domain, in.domain)
		case t.ConsoleHostname == "":
			if _, err := r.seats().SetTenantConsoleHostname(ctx, tx, t.ID, in.consoleHostname); err != nil {
				if errors.Is(err, repo.ErrSeatDomainTaken) {
					return inputError("%w", err)
				}
				return failure("set the console hostname: %w", err)
			}
			stored.ConsoleHostname = in.consoleHostname
			out = done("set the console hostname of the stored seat")
		case !sameHost(t.ConsoleHostname, in.consoleHostname):
			return inputError("the seat %q is stored with the console hostname %q, not %q",
				t.ID, t.ConsoleHostname, in.consoleHostname)
		default:
			out = kept("the seat is stored, %s; settings apply only when a seat is created", t.Status)
		}
		return nil
	})
	if err != nil {
		return repo.Tenant{}, outcome{}, err
	}
	r.noteSeat(stored)
	return stored, out, nil
}

// checkDNS is step 3: both hostnames resolve, and every address they resolve
// to is one of the platform's public addresses.
func (r *runner) checkDNS(ctx context.Context, in prepareInput) (outcome, error) {
	for _, host := range []string{in.domain, in.consoleHostname} {
		var addrs []net.IPAddr
		err := within(ctx, dnsLookupTimeout, func(ctx context.Context) error {
			var err error
			addrs, err = r.deps.Resolver.LookupIPAddr(ctx, host)
			return err
		})
		if err != nil {
			return outcome{}, failure("resolve %s: %w", host, err)
		}
		if len(addrs) == 0 {
			return outcome{}, failure("%s resolves to no address", host)
		}
		for _, a := range addrs {
			if !slices.ContainsFunc(in.publicAddresses, a.IP.Equal) {
				return outcome{}, failure("%s resolves to %s, which is not one of the public addresses %s",
					host, a.IP, in.publicAddresses.String())
			}
		}
	}
	return kept("%s and %s resolve to the public addresses", in.domain, in.consoleHostname), nil
}
