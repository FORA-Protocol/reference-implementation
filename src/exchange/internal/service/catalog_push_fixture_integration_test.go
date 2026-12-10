//go:build integration

package service_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/structpb"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// The catalog push suites in this package drive CatalogService.PushResources
// directly, below the RPC, for the behaviors the RPC cannot reach: a failure
// injected into the catalog repository, or an entry the wire rules would have
// refused before the service ran. This file is the arrange they share.

// pushTestExchangeDomain is this test Exchange's own domain. The manifest stub
// attests resource_owner_id on an AuthorizedExchange entry for it, and the service
// is constructed with the same value, so the resource-owner gate accepts.
const pushTestExchangeDomain = "exchange.test"

// pushTestSiteDomain is the publisher site the entries are pushed for. It is a
// different namespace from pushTestExchangeDomain above: the seat answers on
// one, the publisher serves its own manifest on the other.
const pushTestSiteDomain = "pub.example"

// authorizeAllManifests authorizes any caller pushing for its own domain and
// attests a resource_owner_id for pushTestExchangeDomain: Get returns a publisher
// manifest whose domain equals the requested host (so AuthorizesContributor(m,
// caller) is true when caller == host) and which carries the payee attestation the
// resource-owner gate requires.
type authorizeAllManifests struct{}

func (authorizeAllManifests) Get(_ context.Context, host string) (*forawellknown.Manifest, error) {
	ext, err := structpb.NewStruct(map[string]any{"resource_owner_id": "owner-" + host})
	if err != nil {
		return nil, err
	}
	return &forawellknown.Manifest{
		Ver: forawellknown.Version, Role: forawellknown.RolePublisher, Domain: host,
		Exchanges: []*forav1.AuthorizedExchange{{Domain: pushTestExchangeDomain, Ext: ext}},
	}, nil
}

// nopRegistry satisfies agentreg.Registry; PushResources never calls it (Gate 1,
// caller-signature, runs in the transport layer, not the service).
type nopRegistry struct{}

func (nopRegistry) LookupPublicKey(context.Context, string) (ed25519.PublicKey, error) {
	return nil, errors.New("not used")
}
func (nopRegistry) RegisterFromDirectory(context.Context, string, string) error { return nil }
func (nopRegistry) RefreshDirectoryKey(context.Context, string) error           { return nil }

// newPushService arranges a push the service accepts, and returns the service
// with ctx selecting the seat.
//
// The seat, t1, answers on pushTestExchangeDomain: the push resolves the seat
// from the request Host, not from the entry's domain. No public RPC creates a
// seat, so it is arranged through repo.SeatProvisionRepo, the port a
// deployment's boot fixture provisions its seats through. Each domain in sites
// becomes a site under its own payee, "owner-<domain>" — the payee
// authorizeAllManifests attests — listed ACTIVE on the seat. Without all three a
// push for the site is refused before any upsert runs.
//
// catalog is the repository the service writes through: the real one, or a
// wrapper a test injects a failure with.
func newPushService(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool, catalog repo.CatalogRepo, sites ...string,
) (*service.CatalogService, context.Context) {
	t.Helper()
	repotest.SeedSeat(t, ctx, pool, repotest.Seat{ID: "t1", Domain: pushTestExchangeDomain, Ed25519KeyRef: "k"})
	for _, site := range sites {
		repotest.SeedSite(t, ctx, pool, repotest.Site{
			SeatTenantID: "t1",
			Domain:       site,
			PublisherID:  "owner-" + site,
			NewPublisher: true,
		})
	}
	queries := sqlc.New(pool)
	svc := service.NewCatalogService(service.CatalogDeps{
		Catalog:   catalog,
		Sites:     repo.NewPublisherDomainReadRepo(queries),
		Listings:  repo.NewPublisherListingReadRepo(queries),
		Registry:  nopRegistry{},
		Manifests: authorizeAllManifests{},
		TxRunner:  sharedb.PoolRunner{Pool: pool},
	})
	// The push is served as the seat its Host selected, here seat t1.
	tenant, err := repo.NewTenantReadRepo(queries).ByID(ctx, "t1")
	if err != nil {
		t.Fatalf("read seat t1: %v", err)
	}
	return svc, tenantmap.WithTenant(ctx, tenant)
}

// pushRequest is a push of entries to seat t1, sent as callerID.
func pushRequest(callerID string, entries ...*forav1.ResourceEntry) *forav1.PushResourcesRequest {
	return &forav1.PushResourcesRequest{
		Exchange: pushTestExchangeDomain,
		Ver:      helpers.ProtocolVersion,
		TenantId: "t1",
		CallerId: callerID,
		Entries:  entries,
	}
}
