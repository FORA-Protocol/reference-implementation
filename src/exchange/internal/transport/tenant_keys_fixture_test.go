//go:build integration

package transport_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pemkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys/tenantkeystest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// keyRig is the harness with its seats' keys read from per-seat key folders,
// the production key store, by a seat map the test rereads itself: each
// reread stands for the 30-second reread in production.
type keyRig struct {
	h       *testHarness
	pool    *pgxpool.Pool
	root    string
	tenants *tenantmap.Map
}

// newKeyRig serves the harness seat with the key file "a-1" in its key folder.
func newKeyRig(t *testing.T) *keyRig {
	t.Helper()
	return newKeyRigWithSoR(t, nil)
}

// newKeyRigWithSoR is newKeyRig over the given system of record (nil: the
// harness default).
func newKeyRigWithSoR(t *testing.T, accounts sor.Adapter) *keyRig {
	t.Helper()
	r := &keyRig{root: t.TempDir()}
	store := tenantkeys.NewStore(tenantkeys.FolderSource(r.root), time.Now)
	r.h = newTestHarnessWith(t, harnessOptions{
		sor:        accounts,
		tenantKeys: store,
		manifests:  tenantManifests{},
		tenants: func(t *testing.T, pool *pgxpool.Pool) *tenantmap.Map {
			t.Helper()
			r.pool = pool
			tenant, err := repo.NewTenantListRepo(sqlc.New(pool)).ListAll(t.Context())
			if err != nil || len(tenant) != 1 {
				t.Fatalf("harness seats = %d (err %v), want 1", len(tenant), err)
			}
			r.addKey(t, tenant[0].ID, "a-1")
			r.switchKey(t, tenant[0].ID, "a-1")
			r.tenants = tenantmap.New(repo.NewTenantListRepo(sqlc.New(pool)), clock.System{},
				testutil.DiscardLogger(), store.Load)
			r.reread(t)
			return r.tenants
		},
	})
	return r
}

// tenantBSite is the publisher site listed on seat B.
const tenantBSite = "publisher-tenantb.example"

// tenantManifests serves each site the document the console generates for it:
// seat B's site authorizes seat B, and every other site the harness seat.
type tenantManifests struct{}

func (tenantManifests) Get(ctx context.Context, domain string) (*forawellknown.Manifest, error) {
	if domain == tenantBSite {
		return exchangetest.PublisherManifest(tenantBDomain(), "agent-test", domain, harnessResourceOwner), nil
	}
	return newAllowAllManifestCache("agent-test").Get(ctx, domain)
}

// addTenantB adds the second seat with the key file "b-1" and a publisher site
// listed on it, and returns the seat id and the site's domain.
func (r *keyRig) addTenantB(t *testing.T) (string, string) {
	t.Helper()
	id, _ := r.h.addTenant(t, tenantBSlug, "agent-tenantb")
	r.addKey(t, id, "b-1")
	r.switchKey(t, id, "b-1")
	site := tenantBSite
	repotest.SeedSite(t, r.h.ctx, r.pool, repotest.Site{
		SeatTenantID: id, Domain: site, PublisherID: harnessResourceOwner,
	})
	r.reread(t)
	return id, site
}

// registerAt registers the harness caller on the seat at host, as an agent
// registers with each seat it buys from, and funds its account there the way
// the harness funds the default caller's. It returns the seat's billing_ref.
func (r *keyRig) registerAt(t *testing.T, host, tenantID string) string {
	t.Helper()
	ref := registerCallerAt(t, r.h.ctx, clientAt(r.h, host), host)
	if err := r.h.billing.Credit(
		r.h.ctx,
		billing.AgentAccount{Seat: ledgerSeatOf(t, r.h.ctx, r.h.queries, tenantID), BillingRef: ref},
		mustBillingAmount(t, "10.00", harnessCurrency),
		"fund-"+tenantID,
	); err != nil {
		t.Fatalf("fund the caller on %s: %v", host, err)
	}
	return ref
}

func (r *keyRig) keyFile(tenantID, ref string) string {
	return tenantkeystest.KeyFile(r.root, tenantID, ref)
}

// addKey writes a new key file named ref into the seat's key folder, as the
// setup command and the rotation command do.
func (r *keyRig) addKey(t *testing.T, tenantID, ref string) ed25519.PrivateKey {
	t.Helper()
	priv, _ := tenantkeystest.AddKey(t, r.root, tenantID, ref)
	return priv
}

// switchKey names ref as the seat's signing key. Arranged through the
// provisioning port: no public setup or rotation command exists yet.
func (r *keyRig) switchKey(t *testing.T, tenantID, ref string) {
	t.Helper()
	err := sharedb.WithTx(t.Context(), r.pool, func(tx pgx.Tx) error {
		n, err := repo.NewSeatProvisionRepo().SetTenantEd25519KeyRef(t.Context(), tx, tenantID, ref)
		if err == nil && n != 1 {
			t.Fatalf("switch key of %s: %d rows", tenantID, n)
		}
		return err
	})
	if err != nil {
		t.Fatalf("switch key of %s: %v", tenantID, err)
	}
}

func (r *keyRig) reread(t *testing.T) {
	t.Helper()
	if err := r.tenants.Load(t.Context()); err != nil {
		t.Fatalf("reread seats: %v", err)
	}
}

// folder lists the seat's key folder as name → bytes, to show nothing was
// created or replaced.
func (r *keyRig) folder(t *testing.T, tenantID string) map[string][]byte {
	t.Helper()
	dir := tenantkeys.Folder(r.root, tenantID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = raw
	}
	return out
}

// directoryAt fetches the key directory served on host, checks its response
// signature by every listed key, and returns the listed keys.
func (r *keyRig) directoryAt(t *testing.T, host string) []ed25519.PublicKey {
	t.Helper()
	status, header, body := r.getAt(t, host, forawellknown.WBAPath)
	if status != http.StatusOK {
		t.Fatalf("directory at %s = %d, want 200", host, status)
	}
	if bytes.Contains(body, []byte(`"d"`)) {
		t.Fatalf("directory at %s carries private key material: %s", host, body)
	}
	f, err := forawellknown.ParseWBA(body)
	if err != nil {
		t.Fatalf("directory at %s: %v", host, err)
	}
	pubs := make([]ed25519.PublicKey, 0, len(f.GetKeys()))
	for _, k := range f.GetKeys() {
		pub, err := forawellknown.PublicKey(k)
		if err != nil {
			t.Fatal(err)
		}
		pubs = append(pubs, pub)
	}
	verified, err := helpers.VerifyDirectoryResponse(host, header, body, pubs, time.Now())
	if err != nil || len(verified) != len(pubs) {
		t.Fatalf("directory at %s is not signed by each listed key: verified=%v err=%v", host, verified, err)
	}
	return pubs
}

func (r *keyRig) getAt(t *testing.T, host, path string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(r.h.ctx, http.MethodGet, "http://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: r.h.baseTransport}).Do(req)
	if err != nil {
		t.Fatalf("GET %s at %s: %v", path, host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body
}

// pushAt lists one priced resource at site+path on the seat at host and
// returns its URI.
func (r *keyRig) pushAt(t *testing.T, host, id, site, path string) string {
	t.Helper()
	_, err := catalogClientAt(r.h, host).PushResources(r.h.ctx, connect.NewRequest(
		exchangetest.PushRequest(host, id, "agent-test", []*forav1.ResourceEntry{{
			Domain: site, Path: path, Terms: []*forav1.LicenseTerm{seedPricedTerm()},
		}})))
	if err != nil {
		t.Fatalf("push %s%s at %s: %v", site, path, host, err)
	}
	return "https://" + site + path
}

// offerAt discovers uri on the seat at host and returns its one offer.
func (r *keyRig) offerAt(t testing.TB, host, uri string) (*forav1.Offer, error) {
	resp, err := discoverAt(r.h, clientAt(r.h, host), host, uri)
	if err != nil {
		return nil, err
	}
	offers := resp.GetOffers()
	if len(offers) != 1 {
		t.Errorf("discover %s at %s: %d offers, want 1", uri, host, len(offers))
		return nil, err
	}
	return offers[0], nil
}

// execute buys offer on the harness seat as the harness caller.
func (r *keyRig) execute(
	t *testing.T, offer *forav1.Offer,
) (*connect.Response[forav1.TransactionResponse], error) {
	t.Helper()
	return executeClaimedAs(t, r.h, r.callerAt(harnessExchangeDomain), "tx-"+uuid.NewString(), offer)
}

// callerAt is the harness caller addressing the seat at host.
func (r *keyRig) callerAt(host string) executeCaller {
	return executeCaller{client: clientAt(r.h, host), requester: agentRequester(), priv: r.h.callerPriv}
}

// readKey reads the private key the seat's key file ref holds.
func (r *keyRig) readKey(tenantID, ref string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(r.keyFile(tenantID, ref))
	if err != nil {
		return nil, err
	}
	return pemkeys.ParseEd25519Private(raw)
}

// signedBy reports whether offer's signature verifies with pub.
func signedBy(offer *forav1.Offer, pub ed25519.PublicKey) bool {
	return helpers.VerifyOffer(offer, offer.GetSignature(), pub) == nil
}
