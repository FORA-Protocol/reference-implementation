package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// startTenantMap reads every seat this process serves, after the boot fixture
// has created its own, and rereads them until ctx ends. A failed first read
// stops the boot: an Exchange that cannot tell its seats apart must not serve
// any.
func startTenantMap(
	ctx context.Context, logger *slog.Logger, queries *sqlc.Queries, keys *tenantkeys.Store,
	settings ...tenantmap.Check,
) (*tenantmap.Map, error) {
	tenants := tenantmap.New(repo.NewTenantListRepo(queries), clock.System{}, logger, tenantChecks(keys, settings...)...)
	if err := tenants.Load(ctx); err != nil {
		return nil, err
	}
	go tenants.Run(ctx)
	return tenants, nil
}

// tenantChecks are what makes a seat usable. A seat that fails one answers
// unavailable on its hostnames, and nothing from another seat is used instead.
//
// settings check the seat's own terms and welcome credit, where its row sets
// them, with the validation the environment values get at boot. A seat's value
// that fails is never replaced by the environment's.
func tenantChecks(keys *tenantkeys.Store, settings ...tenantmap.Check) []tenantmap.Check {
	return append([]tenantmap.Check{
		// The domain is the seat's identity on every addressed request and
		// every offer, so it must be a bare domain.
		func(_ context.Context, t repo.Tenant) error {
			if !helpers.IsBareDomain(t.Domain) {
				return fmt.Errorf("seat domain %q is not a bare domain", t.Domain)
			}
			return nil
		},
		// The seat signs its offers and delivery URLs with its own keys, read
		// again on every reread: a key file added or removed, or a switch of
		// the signing key ref, takes effect here.
		func(ctx context.Context, t repo.Tenant) error {
			if err := keys.Load(ctx, t); err != nil {
				return fmt.Errorf("seat Ed25519 keys: %w", err)
			}
			return nil
		},
	}, settings...)
}
