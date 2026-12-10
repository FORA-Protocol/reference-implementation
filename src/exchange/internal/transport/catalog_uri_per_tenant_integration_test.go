//go:build integration

package transport_test

import (
	"cmp"
	"context"
	"log/slog"
	"sync"
	"testing"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"google.golang.org/protobuf/proto"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// A catalog URI is unique within one tenant, not across tenants: a site listed
// on two seats has its pages in both catalogs, each under that seat's terms.
// These tests push to both seats of one Exchange, selected by Host, and read
// every result back through DiscoverResources on the seat that stored it. Every
// leg is a protocol round-trip through the public RPCs.

// servedTenantPair is the harness seat (A) and seat B, both served by one
// Exchange, with the harness site listed active on both and a site manifest
// that authorizes both seats. logs captures the server's structured log, so a
// refusal's audit line can be asserted.
type servedTenantPair struct {
	h       *testHarness
	tenantB string
	logs    *safeBuffer
}

func newServedTenantPair(t *testing.T) *servedTenantPair {
	t.Helper()
	return newServedTenantPairWith(t, harnessOptions{manifests: bothTenantsManifests{}})
}

// newServedTenantPairWith is newServedTenantPair over the harness options a
// test chooses: the site manifests (a bothTenantsManifests), and the billing
// adapter and currencies for a test that charges on a real ledger. The logger
// is always the capturing one.
func newServedTenantPairWith(t *testing.T, opts harnessOptions) *servedTenantPair {
	t.Helper()
	logs := &safeBuffer{}
	opts.logger = slog.New(slog.NewJSONHandler(logs, nil))
	h := newTestHarnessWith(t, opts)
	tenantB, _ := h.addTenant(t, tenantBSlug, "agent-tenantb")
	// The site is registered once, by the harness, and listed on each seat
	// that sells it.
	repotest.SeedListing(t, h.ctx, h.pool, repotest.Site{SeatTenantID: tenantB, Domain: h.siteDomain})
	return &servedTenantPair{h: h, tenantB: tenantB, logs: logs}
}

// bothTenantsManifests serves every site the document the console generates
// for a site listed on the harness seat and on seat B: one exchanges[] entry
// per seat, each attesting the harness payee. payeeB, when set, is the payee
// seat B's entry attests instead.
type bothTenantsManifests struct{ payeeB string }

func (c bothTenantsManifests) Get(ctx context.Context, domain string) (*forawellknown.Manifest, error) {
	m, err := newAllowAllManifestCache("agent-test").Get(ctx, domain)
	if err != nil {
		return nil, err
	}
	payeeB := cmp.Or(c.payeeB, harnessResourceOwner)
	other := exchangetest.PublisherManifest(tenantBDomain(), "agent-test", domain, payeeB)
	m.Exchanges = append(m.Exchanges, other.GetExchanges()...)
	return m, nil
}

func (p *servedTenantPair) viewA() tenantView {
	return tenantView{host: harnessExchangeDomain, id: p.h.tenantID, rate: rateTenantA}
}

func (p *servedTenantPair) viewB() tenantView {
	return tenantView{host: tenantBDomain(), id: p.tenantB, rate: rateTenantB}
}

// push lists the harness site's path under contentID on the seat v, priced at
// v's rate, through the public PushResources RPC.
func (p *servedTenantPair) push(v tenantView, contentID, path string) error {
	return p.pushSite(v, p.h.siteDomain, contentID, path)
}

// pushSite is push for a page of domain instead of the harness site. The
// request names v.id as its tenant_id and is sent to v.host.
func (p *servedTenantPair) pushSite(v tenantView, domain, contentID, path string) error {
	_, err := catalogClientAt(p.h, v.host).PushResources(p.h.ctx, connect.NewRequest(
		exchangetest.PushRequest(v.host, v.id, p.h.callerID, pricedEntry(v.rate, domain, contentID, path))))
	return err
}

// pricedEntry is the one-entry list a push sends for a page of domain under
// contentID, priced at rate.
func pricedEntry(rate, domain, contentID, path string) []*forav1.ResourceEntry {
	return []*forav1.ResourceEntry{{
		ContentId: proto.String(contentID), Domain: domain, Path: path,
		Terms: []*forav1.LicenseTerm{seedPricedTermAt(rate)},
	}}
}

// discoverOwnTerm checks that the seat v answers uri with one offer carrying
// v's own rate.
func (p *servedTenantPair) discoverOwnTerm(t *testing.T, v tenantView, uri string) {
	t.Helper()
	offerOn(t, p.h, clientAt(p.h, v.host), v.host, uri, v.rate)
}

// TestPushResources_SameURIOnTwoTenantsKeepsEachTenantsTerm pushes one page of
// a site listed on both seats to each seat under a different term. Both pushes
// are accepted, and each seat discovers its own term.
//
// The second case reuses seat A's content id on seat B. It proves the
// resource_id derivation: a push derives the id from the seat its Host
// selected, so seat B gets its own row and seat A's row is not touched. It does
// not reach the upsert's tenant guard, because no public push can name another
// seat's resource_id; the repository tests prove that guard.
func TestPushResources_SameURIOnTwoTenantsKeepsEachTenantsTerm(t *testing.T) {
	for _, tc := range []struct{ name, contentA, contentB string }{
		{"different content ids", "page-on-a", "page-on-b"},
		{"the same content id", "shared-content-id", "shared-content-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newServedTenantPair(t)
			a, b := p.viewA(), p.viewB()
			const path = "/articles/listed-on-both"
			uri := "https://" + p.h.siteDomain + path
			if err := p.push(a, tc.contentA, path); err != nil {
				t.Fatalf("push on seat A: %v", err)
			}
			if err := p.push(b, tc.contentB, path); err != nil {
				t.Fatalf("push of the same URI on seat B: %v", err)
			}
			p.discoverOwnTerm(t, a, uri)
			p.discoverOwnTerm(t, b, uri)
		})
	}
}

// TestPushResources_SameTenantDuplicateURIStillRefused proves the URI
// ownership check still holds within one seat once the URI is stored on two:
// seat B pushing the URI again under a different content id is refused whole,
// with the per-entry reason in the message and in the audit log, and neither
// seat's term changes.
func TestPushResources_SameTenantDuplicateURIStillRefused(t *testing.T) {
	p := newServedTenantPair(t)
	a, b := p.viewA(), p.viewB()
	const path = "/articles/duplicate-on-tenant-b"
	uri := "https://" + p.h.siteDomain + path
	if err := p.push(a, "page", path); err != nil {
		t.Fatalf("push on seat A: %v", err)
	}
	if err := p.push(b, "page", path); err != nil {
		t.Fatalf("push on seat B: %v", err)
	}

	shadow := b
	shadow.rate = "0.09"
	err := p.push(shadow, "shadow", path)
	assertConnectError(t, err, connect.CodeInvalidArgument, service.RejectionReasonURIOwnedByOther)
	assertCatalogRejectLoggedForURI(t, p.logs, uri, service.RejectionReasonURIOwnedByOther)

	p.discoverOwnTerm(t, a, uri)
	p.discoverOwnTerm(t, b, uri)
}

// TestPushResources_ConcurrentSameURIOneTenantStoresOneRow races two pushes of
// the same page under the same content id on one seat, which is what two
// overlapping imports of one site do. Both carry the same resource_id, so the
// second upsert updates the first one's row. Each push either succeeds or is
// refused as the caller's error; neither fails as an internal error, and the
// seat ends with one row.
//
// A race of the same URI under two DIFFERENT content ids on one seat is not
// covered: both pushes can pass the ownership precheck before either commits,
// and the second then fails on the UNIQUE (tenant_id, uri) index, which is the
// backstop for exactly that window.
func TestPushResources_ConcurrentSameURIOneTenantStoresOneRow(t *testing.T) {
	p := newServedTenantPair(t)
	a := p.viewA()
	const path = "/articles/raced-on-one-tenant"
	errs := raceAll(
		func() error { return p.push(a, "raced", path) },
		func() error { return p.push(a, "raced", path) },
	)
	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case connect.CodeOf(err) != connect.CodeInvalidArgument:
			t.Errorf("concurrent push failed with %v (%v), want success or InvalidArgument", connect.CodeOf(err), err)
		}
	}
	if succeeded == 0 {
		t.Fatalf("no concurrent push succeeded: %v", errs)
	}
	p.discoverOwnTerm(t, a, "https://"+p.h.siteDomain+path)
}

// TestPushResources_ConcurrentSameURITwoTenantsStoresTwoRows races the same
// page onto both seats. Both pushes succeed, and each seat discovers its own
// term.
func TestPushResources_ConcurrentSameURITwoTenantsStoresTwoRows(t *testing.T) {
	p := newServedTenantPair(t)
	a, b := p.viewA(), p.viewB()
	const path = "/articles/raced-on-two-tenants"
	errs := raceAll(
		func() error { return p.push(a, "raced", path) },
		func() error { return p.push(b, "raced", path) },
	)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent push %d: %v", i, err)
		}
	}
	uri := "https://" + p.h.siteDomain + path
	p.discoverOwnTerm(t, a, uri)
	p.discoverOwnTerm(t, b, uri)
}

// raceAll starts every fn at once, released together, and returns their
// errors in order.
func raceAll(fns ...func() error) []error {
	errs := make([]error, len(fns))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, fn := range fns {
		wg.Go(func() {
			<-start
			errs[i] = fn()
		})
	}
	close(start)
	wg.Wait()
	return errs
}
