package service

import (
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// ledgerSeat is the billing Seat of a seat row: every billing adapter call the
// service makes passes the Seat built here. A seat whose ledger namespace is
// not assigned yet (billing.ErrSeatLedgerUnassigned, the only error SeatOf
// returns) cannot create an account or move money, so it answers unavailable,
// the same answer as a seat whose key file cannot be read.
func ledgerSeat(tenant repo.Tenant) (billing.Seat, *exchange.Error) {
	seat, err := billing.SeatOf(tenant.ID, tenant.LedgerNamespace)
	if err != nil {
		return billing.Seat{}, exchange.Wrap(exchange.KindUnavailable, err, "seat has no ledger namespace yet")
	}
	return seat, nil
}
