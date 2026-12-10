package seatsetup

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/brokerentry"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The design's key timings (operational limits). A new key signs at the
// earliest keyLeadTime after it is published, so every verifier that fetches
// the key directory holds it first. A previous key stays published for
// keyRetention after its successor began to sign, so what it signed still
// verifies.
const (
	keyLeadTime  = 70 * time.Minute
	keyRetention = 24 * time.Hour
)

// parseTenantReason parses the flags of suspend and resume: --tenant and a
// reason that is not empty.
func parseTenantReason(name string, args []string, r *runner) (string, string, error) {
	var tenantID, reason string
	fs := newFlags(name, r.deps.Stderr)
	fs.StringVar(&tenantID, "tenant", "", "the seat's tenant id")
	fs.StringVar(&reason, "reason", "", "why the seat's status changes")
	if err := parseFlags(fs, args); err != nil {
		return "", "", err
	}
	r.rec.res.TenantID = tenantID
	if err := checkTenantID(tenantID); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(reason) == "" {
		return "", "", inputError("--reason is required: every change of a seat's status records why")
	}
	return tenantID, reason, nil
}

// suspend makes the seat suspended with the operator's reason, and its Broker
// entry BLOCKED.
func suspend(ctx context.Context, r *runner, args []string) error {
	tenantID, reason, err := parseTenantReason("suspend", args, r)
	if err != nil {
		return err
	}
	unlock, err := r.lockSeat(ctx, tenantID)
	if err != nil {
		return err
	}
	defer unlock()
	seat, err := r.readSeat(ctx, tenantID)
	if err != nil {
		return err
	}
	if err := r.rec.step(ctx, "suspend", func() (outcome, error) {
		return r.moveSeat(ctx, &seat, repo.TenantStatusSuspended, reason, brokerentry.TrustBlocked)
	}); err != nil {
		return err
	}
	return r.rec.step(ctx, "broker_entry", func() (outcome, error) {
		return r.setBrokerEntry(ctx, r.entryChange(seat, brokerentry.TrustBlocked))
	})
}

// resume makes a suspended seat active again once its signing key has been
// published for the lead time and every activation check passes, then makes
// its Broker entry VERIFIED. A pending seat is activated by activate instead.
func resume(ctx context.Context, r *runner, args []string) error {
	tenantID, reason, err := parseTenantReason("resume", args, r)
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
	if seat.Status == repo.TenantStatusPending {
		return inputError("the seat %q is pending: activate makes it active", tenantID)
	}
	if err := r.rec.step(ctx, "lead_time", func() (outcome, error) { return r.checkLeadTime(ctx, seat) }); err != nil {
		return err
	}
	if err := r.runChecks(ctx, seat, r.statusClient(roots)); err != nil {
		return err
	}
	if err := r.rec.step(ctx, "resume", func() (outcome, error) {
		return r.moveSeat(ctx, &seat, repo.TenantStatusActive, reason, brokerentry.TrustVerified)
	}); err != nil {
		return err
	}
	return r.rec.step(ctx, "broker_entry", func() (outcome, error) {
		return r.setBrokerEntry(ctx, r.entryChange(seat, brokerentry.TrustVerified))
	})
}

// checkLeadTime refuses a signing key published less than keyLeadTime ago, or
// revoked. A signing key with no history signed before the seat's first
// rotation, and its publication is not recorded.
func (r *runner) checkLeadTime(ctx context.Context, seat repo.Tenant) (outcome, error) {
	keys, err := r.tenantKeys().List(ctx, seat.ID)
	if err != nil {
		return outcome{}, failure("read the seat's keys: %w", err)
	}
	for _, k := range keys {
		if k.KeyRef != seat.Ed25519KeyRef {
			continue
		}
		if k.RetiredAt != nil {
			return outcome{}, failure("the signing key %s is revoked: run rotate first", k.KeyRef)
		}
		if from := k.PublishedAt.Add(keyLeadTime); r.deps.Clock.Now().Before(from) {
			return outcome{}, failure("the signing key %s was published at %s: the seat can resume from %s",
				k.KeyRef, stamp(k.PublishedAt), stamp(from))
		}
		return kept("the signing key %s was published at %s", k.KeyRef, stamp(k.PublishedAt)), nil
	}
	return kept("the signing key %s signed before the seat's first rotation", seat.Ed25519KeyRef), nil
}

// moveSeat moves the seat to status with reason, and writes its Broker entry
// trust before the status change commits. A failed entry write rolls the
// status back, so the seat never takes business the Broker entry does not
// allow, nor stops while its entry still says it may take it. A seat already in
// status is left as it is; the caller's broker_entry step repairs its entry.
func (r *runner) moveSeat(
	ctx context.Context, seat *repo.Tenant, status repo.TenantStatus, reason, trust string,
) (outcome, error) {
	if seat.Status == status {
		return kept("the seat is %s already", status), nil
	}
	var entryErr error
	if err := r.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := r.seats().SetTenantStatus(ctx, tx, seat.ID, status, reason); err != nil {
			return err
		}
		_, entryErr = r.setBrokerEntry(ctx, r.entryChange(*seat, trust))
		return entryErr
	}); err != nil {
		if entryErr != nil {
			return outcome{}, entryErr
		}
		return outcome{}, failure("make the seat %s: %w", status, err)
	}
	seat.Status = status
	r.rec.res.Status = string(status)
	return done("the seat is %s, its Broker entry %s: %s", status, trust, reason), nil
}

// entryChange sets the seat's Broker entry to trust. An entry the file lacks is
// added under the seat's tenant id; the current seat's entry is never added
// here, because only prepare knows the id the Broker holds it under.
func (r *runner) entryChange(seat repo.Tenant, trust string) entryChange {
	newID := seat.ID
	if r.isCurrent(seat.Domain) {
		newID = ""
	}
	return entryChange{domain: seat.Domain, trust: trust, newID: newID}
}

// tenantKeys is the key-history port.
func (r *runner) tenantKeys() repo.TenantKeyRepo { return repo.NewTenantKeyRepo(sqlc.New(r.pool)) }
