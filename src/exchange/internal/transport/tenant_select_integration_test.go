//go:build integration

package transport_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo/repotest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// One Exchange process serves several seats, and every public request selects
// its seat from the Host it arrives on. These tests drive that through the
// public surface: the RPCs and the documents, addressed by hostname, over the
// production middleware chain. Each leg is a protocol round-trip: the request
// goes in through the RPC and the answer is read back through an RPC.

// seatB is the second seat the tests serve beside the harness seat.
const tenantBSlug = "tenantb"

func tenantBDomain() string { return "seat-" + tenantBSlug + ".example" }

// clientAt is the harness's own signed ExchangeService client, addressed to the
// seat at host instead of the harness seat.
func clientAt(h *testHarness, host string) foraconnect.ExchangeServiceClient {
	return clientAs(h, host, h.callerID, h.callerPriv)
}

// clientAs is clientAt signing as keyID with priv: another agent, or the
// Broker when keyID is its directory host.
func clientAs(h *testHarness, host, keyID string, priv ed25519.PrivateKey) foraconnect.ExchangeServiceClient {
	return foraconnect.NewExchangeServiceClient(
		&http.Client{Transport: newSigningTransport(h.baseTransport, keyID, priv)},
		"http://"+host, connect.WithGRPC())
}

// catalogClientAt is clientAt for the catalog push.
func catalogClientAt(h *testHarness, host string) foraconnect.CatalogServiceClient {
	return catalogClientAs(h, host, h.callerID, h.callerPriv)
}

// catalogClientAs is catalogClientAt signing as the caller agentID with priv.
func catalogClientAs(h *testHarness, host, agentID string, priv ed25519.PrivateKey) foraconnect.CatalogServiceClient {
	return foraconnect.NewCatalogServiceClient(
		&http.Client{Transport: newSigningTransport(h.baseTransport, agentID, priv)},
		"http://"+host, connect.WithGRPC())
}

// discoverAt asks the seat at host about uri, naming exchange as the recipient.
func discoverAt(
	h *testHarness, client foraconnect.ExchangeServiceClient, exchange, uri string,
) (*forav1.ResourceResponse, error) {
	resp, err := client.DiscoverResources(h.ctx, connect.NewRequest(exchangetest.ResourceQuery(
		exchange, newRequester("agent-test", "agent.example"), []string{uri})))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// seededResource pushes one priced resource to the harness seat and returns its
// URI.
func seededResource(t *testing.T, h *testHarness) string {
	t.Helper()
	pushDiscoverTermOffer(t, h, "/articles/selected", seedPricedTerm())
	return "https://" + h.siteDomain + "/articles/selected"
}

// assertOwnTenant checks that resp is the harness seat's answer for its own
// resource: it names the harness seat and carries an offer naming it.
func assertOwnTenant(resp *forav1.ResourceResponse) error {
	if resp.GetExchange() != harnessExchangeDomain {
		return fmt.Errorf("answer names %q, want %q", resp.GetExchange(), harnessExchangeDomain)
	}
	offers := resp.GetOfferGroups()[0].GetOffers()
	if len(offers) != 1 || offers[0].GetExchange() != harnessExchangeDomain {
		return fmt.Errorf("offers = %v, want one offer naming %q", offers, harnessExchangeDomain)
	}
	return nil
}

// assertOtherTenant checks that resp is seat B's answer for the harness seat's
// resource: it names seat B and finds the resource absent from B's catalog.
func assertOtherTenant(resp *forav1.ResourceResponse) error {
	if resp.GetExchange() != tenantBDomain() {
		return fmt.Errorf("answer names %q, want %q", resp.GetExchange(), tenantBDomain())
	}
	group := resp.GetOfferGroups()[0]
	if len(group.GetOffers()) != 0 ||
		group.GetAbsenceReason() != forav1.OfferAbsenceReason_OFFER_ABSENCE_REASON_NOT_IN_CATALOG {
		return fmt.Errorf("seat B answered %v, want not in catalog", group)
	}
	return nil
}

func TestTenantSelection_TwoHostsSelectTwoTenantsUnderConcurrentRequests(t *testing.T) {
	h := newTestHarness(t)
	h.addTenant(t, tenantBSlug, "agent-tenantb")
	uri := seededResource(t, h)
	clientA, clientB := clientAt(h, harnessExchangeDomain), clientAt(h, tenantBDomain())

	const perTenant = 10
	errs := make(chan error, 2*perTenant)
	var wg sync.WaitGroup
	for range perTenant {
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp, err := discoverAt(h, clientA, harnessExchangeDomain, uri)
			if err == nil {
				err = assertOwnTenant(resp)
			}
			errs <- err
		}()
		go func() {
			defer wg.Done()
			resp, err := discoverAt(h, clientB, tenantBDomain(), uri)
			if err == nil {
				err = assertOtherTenant(resp)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestTenantSelection_UnknownHostAndIPAddressAreRefusedWithNoSideEffect(t *testing.T) {
	h := newTestHarness(t)
	listener := h.server.Listener.Addr().String()
	for _, host := range []string{"unknown.example", listener} {
		t.Run(host, func(t *testing.T) {
			_, err := discoverAt(h, clientAt(h, host), host, "https://"+h.siteDomain+"/articles/x")
			if code := connect.CodeOf(err); code != connect.CodeNotFound {
				t.Fatalf("discover at %s: code = %v (err %v), want NotFound", host, code, err)
			}
			_, err = catalogClientAt(h, host).PushResources(h.ctx, connect.NewRequest(
				exchangetest.PushRequest(host, h.tenantID, "agent-test", []*forav1.ResourceEntry{{
					Domain: h.siteDomain, Path: "/articles/unknown-host", Terms: []*forav1.LicenseTerm{seedPricedTerm()},
				}})))
			if code := connect.CodeOf(err); code != connect.CodeNotFound {
				t.Fatalf("push at %s: code = %v (err %v), want NotFound", host, code, err)
			}
			status := getDocument(t, h, host, "/.well-known/fora.json")
			if status != http.StatusNotFound {
				t.Fatalf("manifest at %s: status = %d, want 404", host, status)
			}
		})
	}
	// Nothing the refused pushes carried reached the harness seat's catalog.
	resp, err := discoverAt(h, h.exchangeClient, harnessExchangeDomain, "https://"+h.siteDomain+"/articles/unknown-host")
	if err != nil {
		t.Fatalf("discover on the harness seat: %v", err)
	}
	if len(resp.GetOfferGroups()[0].GetOffers()) != 0 {
		t.Fatal("a push refused for its host was stored")
	}
}

// getDocument fetches path from the server addressed as host and returns the
// status.
func getDocument(t *testing.T, h *testHarness, host, path string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(h.ctx, http.MethodGet, "http://"+host+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: h.baseTransport}).Do(req)
	if err != nil {
		t.Fatalf("GET %s at %s: %v", path, host, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// forwardedHost adds an X-Forwarded-Host header to every request.
type forwardedHost struct {
	base  http.RoundTripper
	value string
}

func (f forwardedHost) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Forwarded-Host", f.value)
	return f.base.RoundTrip(r)
}

func TestTenantSelection_XForwardedHostDoesNotSelectTheTenant(t *testing.T) {
	for _, trust := range []bool{false, true} {
		t.Run(fmt.Sprintf("trust_proxy_headers=%v", trust), func(t *testing.T) {
			h := newTestHarnessWith(t, harnessOptions{trustProxyHeaders: trust})
			h.addTenant(t, tenantBSlug, "agent-tenantb")
			uri := seededResource(t, h)
			client := foraconnect.NewExchangeServiceClient(&http.Client{Transport: forwardedHost{
				base:  newSigningTransport(h.baseTransport, h.callerID, h.callerPriv),
				value: tenantBDomain(),
			}}, h.server.URL, connect.WithGRPC())
			resp, err := discoverAt(h, client, harnessExchangeDomain, uri)
			if err != nil {
				t.Fatalf("discover with X-Forwarded-Host naming seat B: %v", err)
			}
			if err := assertOwnTenant(resp); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTenantSelection_APayloadTenantIDCannotOverrideTheSelectedTenant(t *testing.T) {
	h := newTestHarness(t)
	tenantB, _ := h.addTenant(t, tenantBSlug, "agent-tenantb")
	path := "/articles/payload-tenant"

	// Addressed to the harness seat, naming seat B's tenant id in the payload.
	resp, err := h.catalogClient.PushResources(h.ctx, connect.NewRequest(
		newPushRequest(tenantB, "agent-test", []*forav1.ResourceEntry{{
			Domain: h.siteDomain, Path: path, Terms: []*forav1.LicenseTerm{seedPricedTerm()},
		}})))
	if err == nil && resp.Msg.GetAccepted() != 0 {
		t.Fatalf("a push naming another seat's tenant id was accepted: %v", resp.Msg)
	}
	// Seat B's catalog does not hold it.
	b, err := discoverAt(h, clientAt(h, tenantBDomain()), tenantBDomain(), "https://"+h.siteDomain+path)
	if err != nil {
		t.Fatalf("discover on seat B: %v", err)
	}
	if len(b.GetOfferGroups()[0].GetOffers()) != 0 {
		t.Fatal("seat B serves an entry pushed to the harness seat")
	}
}

// The recipient a request names must be the seat its Host selected.
func TestRecipientCheck_ARequestToOneTenantNamingAnotherIsRefused(t *testing.T) {
	h := newTestHarness(t)
	h.addTenant(t, tenantBSlug, "agent-tenantb")
	uri := seededResource(t, h)

	_, err := discoverAt(h, h.exchangeClient, tenantBDomain(), uri)
	assertConnectCode(t, err, connect.CodeInvalidArgument)

	path := "/articles/misaddressed"
	_, err = h.catalogClient.PushResources(h.ctx, connect.NewRequest(
		exchangetest.PushRequest(tenantBDomain(), h.tenantID, "agent-test", []*forav1.ResourceEntry{{
			Domain: h.siteDomain, Path: path, Terms: []*forav1.LicenseTerm{seedPricedTerm()},
		}})))
	assertConnectCode(t, err, connect.CodeInvalidArgument)
	stored, err := discoverAt(h, h.exchangeClient, harnessExchangeDomain, "https://"+h.siteDomain+path)
	if err != nil {
		t.Fatalf("discover on the harness seat: %v", err)
	}
	if len(stored.GetOfferGroups()[0].GetOffers()) != 0 {
		t.Fatal("a push naming another seat was stored")
	}

	// The same request naming its own seat passes.
	resp, err := discoverAt(h, h.exchangeClient, harnessExchangeDomain, uri)
	if err != nil {
		t.Fatalf("discover naming its own seat: %v", err)
	}
	if err := assertOwnTenant(resp); err != nil {
		t.Fatal(err)
	}
}

// errTenantBroken is what the test's seat check reports for seat B.
var errTenantBroken = errors.New("seat B cannot be served")

func TestTenantSelection_AnUnusableTenantAnswersUnavailableWhileAnotherKeepsWorking(t *testing.T) {
	brokenID := "t_" + tenantBSlug
	h := newTestHarnessWith(t, harnessOptions{
		tenants: func(t *testing.T, pool *pgxpool.Pool) *tenantmap.Map {
			t.Helper()
			// Seat B exists before the map is read, as a seat whose key or
			// settings cannot be loaded would.
			repotest.SeedSeat(t, context.Background(), pool, repotest.Seat{ID: brokenID, Domain: tenantBDomain()})
			tenants := tenantmap.New(repo.NewTenantListRepo(sqlc.New(pool)), clock.System{}, testutil.DiscardLogger(),
				func(_ context.Context, ten repo.Tenant) error {
					if ten.ID == brokenID {
						return errTenantBroken
					}
					return nil
				})
			if err := tenants.Load(context.Background()); err != nil {
				t.Fatalf("load seats: %v", err)
			}
			return tenants
		},
	})
	uri := seededResource(t, h)

	_, err := discoverAt(h, clientAt(h, tenantBDomain()), tenantBDomain(), uri)
	assertConnectCode(t, err, connect.CodeUnavailable)
	if status := getDocument(t, h, tenantBDomain(), "/.well-known/fora.json"); status != http.StatusServiceUnavailable {
		t.Fatalf("seat B's manifest: status = %d, want 503", status)
	}
	resp, err := discoverAt(h, h.exchangeClient, harnessExchangeDomain, uri)
	if err != nil {
		t.Fatalf("the harness seat beside an unusable one: %v", err)
	}
	if err := assertOwnTenant(resp); err != nil {
		t.Fatal(err)
	}
}

// A seat stored while the process runs is served from the next reread, with no
// restart.
func TestTenantSelection_AStoredTenantIsServedAfterTheNextReread(t *testing.T) {
	mapClock := clock.NewDeterministic(time.Now().UTC())
	h := newTestHarnessWith(t, harnessOptions{
		tenants: func(t *testing.T, pool *pgxpool.Pool) *tenantmap.Map {
			t.Helper()
			tenants := tenantmap.New(repo.NewTenantListRepo(sqlc.New(pool)), mapClock, testutil.DiscardLogger())
			if err := tenants.Load(context.Background()); err != nil {
				t.Fatalf("load seats: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go tenants.Run(ctx)
			return tenants
		},
	})
	uri := seededResource(t, h)
	h.addTenant(t, tenantBSlug, "agent-tenantb")

	if _, err := discoverAt(
		h,
		clientAt(h, tenantBDomain()),
		tenantBDomain(),
		uri,
	); connect.CodeOf(
		err,
	) != connect.CodeNotFound {
		t.Fatalf("seat B before a reread: err = %v, want NotFound", err)
	}
	mapClock.Advance(tenantmap.RefreshInterval)
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := discoverAt(h, clientAt(h, tenantBDomain()), tenantBDomain(), uri)
		if err == nil {
			if aerr := assertOtherTenant(resp); aerr != nil {
				t.Fatal(aerr)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("seat B is still not served after a reread: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A seat is found by its hostname whatever port either side names. A seat's
// domain may carry the port its RPCs are addressed at, while a party that
// reaches the same listener through a TLS front sends the bare hostname, and
// the key directory it fetches there is that seat's.
func TestTenantSelection_TheHostIsComparedWithoutItsPort(t *testing.T) {
	h := newTestHarness(t)
	const portedID = "t_ported"
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h.keystore.PutEd25519(repotest.SeatEd25519KeyRef(portedID), pub, priv)
	repotest.SeedSeat(t, h.ctx, h.pool, repotest.Seat{ID: portedID, Domain: "seat-ported.example:8081"})

	for _, host := range []string{"seat-ported.example", "seat-ported.example:443", "SEAT-PORTED.example:8081"} {
		if status := getDocument(t, h, host, keyDirectoryPath); status != http.StatusOK {
			t.Errorf("key directory at %s: status = %d, want 200", host, status)
		}
	}
	uri := seededResource(t, h)
	resp, err := discoverAt(h, clientAt(h, harnessExchangeDomain+":8443"), harnessExchangeDomain, uri)
	if err != nil {
		t.Fatalf("discover at the harness seat with a port: %v", err)
	}
	if err := assertOwnTenant(resp); err != nil {
		t.Fatal(err)
	}
}
