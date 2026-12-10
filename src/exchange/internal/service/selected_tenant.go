package service

import (
	"context"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/exchange"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// selectedTenant returns the seat the request selected by its Host. Every
// seat-scoped operation reads its seat here, never from a process-wide setting:
// the domain it names, the tenant id it writes under and the policies it
// applies are that seat's. A request without one is a wiring fault.
func selectedTenant(ctx context.Context) (repo.Tenant, *exchange.Error) {
	s, err := tenantmap.FromContext(ctx)
	if err != nil {
		return repo.Tenant{}, exchange.Wrap(exchange.KindInternal, err, "no seat selected")
	}
	return s.Tenant, nil
}
