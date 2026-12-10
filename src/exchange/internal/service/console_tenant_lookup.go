package service

import (
	"context"
	"errors"
	"strings"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// ConsoleTenant is the seat a console hostname belongs to, as the console's
// seat lookup answers it.
type ConsoleTenant struct {
	ExchangeHostname string
	KeyDirectoryURL  string
	Status           repo.TenantStatus
}

// ConsoleTenantLookup answers the console's seat lookup: which seat a console
// hostname belongs to. It reads the seat by the hostname the request names, not
// by the Host the request arrived on.
type ConsoleTenantLookup struct {
	tenants repo.TenantConsoleLookupRepo
}

// NewConsoleTenantLookup constructs the lookup over the console-hostname read.
func NewConsoleTenantLookup(tenants repo.TenantConsoleLookupRepo) *ConsoleTenantLookup {
	return &ConsoleTenantLookup{tenants: tenants}
}

// Lookup returns the seat whose console answers on hostname. A hostname no seat
// uses is not_found; so is an empty one, which can name no seat. A seat that is
// pending or suspended is still returned, with its status, because the console
// decides what to show for it.
func (l *ConsoleTenantLookup) Lookup(ctx context.Context, hostname string) (ConsoleTenant, error) {
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		return ConsoleTenant{}, exchange.Newf(exchange.KindNotFound, "no seat has this console hostname")
	}
	t, err := l.tenants.ByConsoleHostname(ctx, hostname)
	if errors.Is(err, repo.ErrTenantNotFound) {
		return ConsoleTenant{}, exchange.Newf(exchange.KindNotFound, "no seat has this console hostname")
	}
	if err != nil {
		return ConsoleTenant{}, exchange.Wrap(exchange.KindInternal, err, "read seat by console hostname")
	}
	return ConsoleTenant{
		ExchangeHostname: t.Domain,
		KeyDirectoryURL:  resolvers.WBADirectoryURL("https", t.Domain),
		Status:           t.Status,
	}, nil
}
