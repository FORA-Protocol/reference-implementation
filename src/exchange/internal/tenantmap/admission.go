package tenantmap

import (
	"context"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The admission rule classifies each operation, not each route, as new or old
// business. New business: agent registration, discovery, a purchase under a new
// idempotency key (an unused offer issued earlier included), a catalog push and
// a console write. Old business: the retry of a completed purchase, which
// returns its stored result, delivery of a paid URL, usage reports, refunds and
// history reads. Refusing the purchase route as a whole would break retries, so
// a purchase asks only once it knows it is not a retry.
//
// Old business needs only a selected seat, which the Host middleware has
// already checked. The seat's state does not matter there, so a pending or
// suspended seat still serves its manifest, its key directory and its old
// business. New business also needs a map read recently enough to trust, and a
// seat that is active in that map.
//
// A stale map is checked before the state. The state a stale map holds may have
// changed since the last good read, so the refusal says "retry shortly" rather
// than repeating a state the Exchange can no longer confirm.

// AdmitNewBusiness returns nil when the selected seat may take new business,
// and the refusal otherwise. A refusal is returned before any side effect.
func AdmitNewBusiness(ctx context.Context) error {
	s, err := FromContext(ctx)
	if err != nil {
		return exchange.Wrap(exchange.KindInternal, err, "no seat selected")
	}
	if s.stale {
		return exchange.Newf(exchange.KindUnavailable,
			"the Exchange cannot confirm the seat's state right now; retry shortly")
	}
	switch s.Tenant.Status {
	case repo.TenantStatusActive:
		return nil
	case repo.TenantStatusPending:
		return exchange.Newf(exchange.KindTenantNotActive,
			"this Exchange is not active yet and accepts no new business")
	case repo.TenantStatusSuspended:
		return exchange.Newf(exchange.KindTenantSuspended,
			"this Exchange is suspended and accepts no new business")
	default:
		return exchange.Newf(exchange.KindInternal, "the seat has an unknown state %q", s.Tenant.Status)
	}
}
