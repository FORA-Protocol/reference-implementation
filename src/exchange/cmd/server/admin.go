package main

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/foraaudience"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/metrics"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// serveExchangeAndAdmin runs the public Exchange listener and the separate
// internal admin listener under one signal-driven shutdown context. The admin
// plane is a distinct port (ADMIN_ADDR) so it can be bound to an internal
// interface and firewalled off the public ingress at deploy time; it
// is never mounted on the public mux.
func serveExchangeAndAdmin(
	ctx context.Context,
	logger *slog.Logger,
	pool *pgxpool.Pool,
	queries *sqlc.Queries,
	wrapped http.Handler,
	audience *foraaudience.Interceptor,
	controlRoutes []transport.AdminRoute,
) error {
	adminHandler, err := buildAdminHandler(logger, pool, queries, audience, controlRoutes)
	if err != nil {
		return err
	}
	return runhttp.ServeGroup(
		ctx, logger,
		runhttp.ServerSpec{Name: "exchange", Addr: runhttp.EnvOr("EXCHANGE_ADDR", ":8081"), Handler: wrapped},
		runhttp.ServerSpec{Name: "admin", Addr: runhttp.EnvOr("ADMIN_ADDR", ":8082"), Handler: adminHandler},
	)
}

// buildAdminHandler builds the AdminService from the pool and queries, then delegates
// the wire assembly — emit-unpopulated codec + bidirectional protovalidate interceptor,
// NO request-signing, RequestID (outermost) then IP-allowlist — to the shared
// transport.WrapAdminSurface, the single constructor this production path and the
// integration harness both call. The admin plane is deliberately NOT wrapped by
// WrapPublicSurface and NOT mounted through the connectserver verify seam: it has no
// verified signer; the network allowlist is the only gate (ADR-022).
//
// controlRoutes are the e2e control service's routes, mounted behind the same
// allowlist. A production build has none (see e2eControls).
func buildAdminHandler(
	logger *slog.Logger, pool *pgxpool.Pool, queries *sqlc.Queries, audience *foraaudience.Interceptor,
	controlRoutes []transport.AdminRoute,
) (http.Handler, error) {
	adminSvc := service.NewAdminServiceFromPool(pool, queries)
	evidenceSvc := service.NewEvidenceReadService(queries)
	return transport.WrapAdminSurface(
		logger, adminSvc, evidenceSvc, runhttp.EnvOr("ADMIN_ALLOWED_CIDRS", ""), audience, controlRoutes...)
}

// metricsRoute mounts the Prometheus metrics on the admin listener, so they sit
// behind the same ADMIN_ALLOWED_CIDRS allowlist as every admin call and nothing
// new is exposed on the public listener. GET only: net/http answers 405 for any
// other method.
func metricsRoute(m *metrics.Exchange) transport.AdminRoute {
	return transport.AdminRoute{Pattern: http.MethodGet + " " + metrics.Path, Handler: m.Handler()}
}
