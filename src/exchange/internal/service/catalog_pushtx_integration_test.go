//go:build integration

package service_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/structpb"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service/servicetest"
)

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

// failOnNthUpsertTx delegates real in-tx upserts but fails the nth call, so a
// prior committed-within-tx insert exists for the rollback to undo.
type failOnNthUpsertTx struct {
	repo.CatalogRepo
	failAt int
	calls  int
}

func (f *failOnNthUpsertTx) UpsertTx(
	ctx context.Context, tx pgx.Tx, e repo.CatalogEntry,
) (repo.CatalogEntry, error) {
	f.calls++
	if f.calls >= f.failAt {
		return repo.CatalogEntry{}, errors.New("injected upsert failure")
	}
	return f.CatalogRepo.UpsertTx(ctx, tx, e)
}

// TestPushResources_AtomicRollbackOnMidBatchFailure proves the accepted-entries
// upsert batch is transactional (Arch rule 7): when the second entry's upsert
// fails, the first entry's insert is rolled back and the catalog stays empty.
func TestPushResources_AtomicRollbackOnMidBatchFailure(t *testing.T) {
	ctx := context.Background()
	pool := servicetest.AcquireTestDB(t, ctx)

	// The site both entries are pushed for must be registered and listed, or the
	// push is refused before any upsert runs and the rollback under test never
	// happens; newPushService arranges both.
	realRepo := repo.NewCatalogRepo(sqlc.New(pool))
	svc := newPushService(t, ctx, pool, &failOnNthUpsertTx{CatalogRepo: realRepo, failAt: 2})

	err := push(ctx, svc,
		&forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: "/a"},
		&forav1.ResourceEntry{Domain: pushTestSiteDomain, Path: "/b"},
	)
	if err == nil {
		t.Fatal("expected PushResources to fail on the injected mid-batch error")
	}

	all, err := realRepo.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("expected 0 catalog rows after rollback, got %d", len(all))
	}
}
