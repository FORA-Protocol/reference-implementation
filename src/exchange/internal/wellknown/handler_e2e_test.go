// End-to-end tests for the Exchange's discovery surface. Every assertion runs
// against the real http.ServeMux round-trip so content-type headers, routing
// patterns, and JSON marshaling are exercised the way production traffic would
// hit them. After the WBA split the surface is two documents: a keyless overlay
// manifest at /.well-known/fora.json and the selected seat's keys published in
// the WBA directory at /.well-known/http-message-signatures-directory.
//
// The seat is selected here by a stand-in for the Host middleware, which puts
// one seat in every request's context. The selection by Host, and two seats'
// directories side by side, are tested through the production public surface
// in the transport package.
package wellknown_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/server"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantkeys"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/wellknown"
)

func httpGet(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // callers close the body
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	return resp
}

func closeResponse(t *testing.T, resp *http.Response) {
	t.Helper()
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
}

// keyNotBefore is when the test seat's keys are read.
var keyNotBefore = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

// exchangeTestDomain is the placeholder host every test in this package
// publishes under. RFC 6761 reserves .example, so it can never resolve to a
// real party.
const exchangeTestDomain = "exchange.example"

// wellknownTenant is the one seat these tests serve.
var wellknownTenant = repo.Tenant{ID: "t_wellknown", Domain: exchangeTestDomain, Ed25519KeyRef: "current"}

// testConfig is the manifest's Config and the seat key it publishes.
type testConfig struct {
	wellknown.Config
	offerKey ed25519.PrivateKey
}

// exchangeConfig is the production-shaped Config every test in this package
// starts from. A test that pins one field adjusts the returned value rather
// than restating the whole thing, so the shared shape moves in one place.
func exchangeConfig(offerKey ed25519.PrivateKey) testConfig {
	hops := int32(4)
	return testConfig{
		Config: wellknown.Config{
			Domain:              exchangeTestDomain,
			Endpoint:            "https://" + exchangeTestDomain,
			CatalogEndpoint:     "https://" + exchangeTestDomain,
			BaseCurrency:        "USD",
			SupportedProfiles:   []string{"fora-news-v1"},
			MaxIntermediaryHops: &hops,
		},
		offerKey: offerKey,
	}
}

// fixedTenantKeys is a key store holding cfg's key as the test seat's one key, read
// at keyNotBefore. reload reads it again at the time now returns.
func fixedTenantKeys(t *testing.T, offerKey ed25519.PrivateKey, now *time.Time) *tenantkeys.Store {
	t.Helper()
	store := tenantkeys.NewStore(
		tenantkeys.FixedSource(tenantkeys.Key{Ref: wellknownTenant.Ed25519KeyRef, Private: offerKey}),
		func() time.Time { return *now })
	if err := store.Load(t.Context(), wellknownTenant); err != nil {
		t.Fatalf("load seat keys: %v", err)
	}
	return store
}

// serveConfig mounts cfg's discovery surface on a real http.ServeMux behind an
// httptest server, every request selecting the test seat, so every assertion
// runs over an actual HTTP round trip.
func serveConfig(t *testing.T, cfg testConfig) *httptest.Server {
	t.Helper()
	readAt := keyNotBefore
	return serveKeys(t, cfg.Config, fixedTenantKeys(t, cfg.offerKey, &readAt))
}

func serveKeys(t *testing.T, cfg wellknown.Config, keys tenantkeys.Resolver) *httptest.Server {
	t.Helper()
	h, err := wellknown.New(cfg)
	if err != nil {
		t.Fatalf("wellknown.New: %v", err)
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	wellknown.NewDirectory(keys, wellknown.OfferKeyLifetime,
		func() time.Time { return keyNotBefore }).RegisterRoutes(mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(tenantmap.WithTenant(r.Context(), wellknownTenant)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newKeyPair returns a fresh Ed25519 offer-signing pair.
func newKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 keygen: %v", err)
	}
	return pub, priv
}

func newTestServer(t *testing.T) (*httptest.Server, ed25519.PrivateKey) {
	t.Helper()
	_, edPriv := newKeyPair(t)
	srv := serveConfig(t, exchangeConfig(edPriv))
	return srv, edPriv
}

// fetchWBAKey fetches the WBA directory and returns the single currently-valid
// offer-signing key, or (nil, false) when none is published/valid.
func fetchWBAKey(t *testing.T, srv *httptest.Server) (ed25519.PublicKey, bool) {
	t.Helper()
	resp := httpGet(t, srv.URL+forawellknown.WBAPath)
	defer closeResponse(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("WBA status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != server.DirectoryMediaType {
		t.Fatalf("WBA Content-Type = %q, want %s", got, server.DirectoryMediaType)
	}
	body, _ := io.ReadAll(resp.Body)
	f, err := forawellknown.ParseWBA(body)
	if err != nil {
		t.Fatalf("served WBA directory invalid: %v", err)
	}
	pub, err := resolvers.ActiveEd25519Key(f, keyNotBefore.Add(time.Hour))
	return pub, err == nil
}

func TestForaManifest_ShapeAndRole(t *testing.T) {
	srv, _ := newTestServer(t)
	// The content type is the one property the shared fetch helper does not
	// carry, so it is asserted on its own response before the document itself
	// is read back through that helper.
	resp := httpGet(t, srv.URL+forawellknown.Path)
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	closeResponse(t, resp)

	m, _ := fetchManifest(t, srv.URL)
	if m.GetDomain() != exchangeTestDomain {
		t.Errorf("domain = %q", m.GetDomain())
	}
	if m.GetBaseCurrency() != "USD" {
		t.Errorf("base_currency = %q, want USD", m.GetBaseCurrency())
	}
	if m.GetMaxIntermediaryHops() != 4 {
		t.Errorf("max_intermediary_hops = %d, want 4", m.GetMaxIntermediaryHops())
	}
	// The offer key lives in the WBA directory, never in the overlay manifest.
	if _, ok := fetchWBAKey(t, srv); !ok {
		t.Errorf("offer key absent from WBA directory")
	}
}

// TestForaWBA_DirectoryResponseIsSignedByTheOfferKey pins that the Exchange's
// key directory answers as every key directory must: under the directory media
// type, with a response signature by the offer key it lists, covering the
// authority the request named. A reader hands out only keys that signed, so an
// unsigned directory would leave every offer this Exchange signs unverifiable.
func TestForaWBA_DirectoryResponseIsSignedByTheOfferKey(t *testing.T) {
	_, priv := newKeyPair(t)
	srv := serveConfig(t, exchangeConfig(priv))
	resp := httpGet(t, srv.URL+forawellknown.WBAPath)
	defer closeResponse(t, resp)
	body, _ := io.ReadAll(resp.Body)
	if ct := resp.Header.Get("Content-Type"); ct != server.DirectoryMediaType {
		t.Fatalf("Content-Type = %q, want %s", ct, server.DirectoryMediaType)
	}
	pub := priv.Public().(ed25519.PublicKey)
	authority := srv.Listener.Addr().String()
	verified, err := helpers.VerifyDirectoryResponse(authority, resp.Header, body,
		[]ed25519.PublicKey{pub}, keyNotBefore.Add(time.Minute))
	if err != nil || !verified[testutil.MustThumbprintPriv(priv)] {
		t.Fatalf("directory response not signed by the offer key: verified=%v err=%v", verified, err)
	}
}

func TestForaWBA_KeyVerifiesOfferSignature(t *testing.T) {
	srv, edPriv := newTestServer(t)
	pub, ok := fetchWBAKey(t, srv)
	if !ok {
		t.Fatal("missing offer key in WBA directory")
	}
	msg := []byte("fora-offer-signature-round-trip")
	if !ed25519.Verify(pub, msg, ed25519.Sign(edPriv, msg)) {
		t.Fatal("published key failed to verify a signature from its private counterpart")
	}
}

// A seat whose keys did not load serves no directory, and nothing in its
// place.
func TestForaWBA_TenantWithoutLoadedKeysAnswersUnavailable(t *testing.T) {
	_, priv := newKeyPair(t)
	unloaded := tenantkeys.NewStore(tenantkeys.FixedSource(tenantkeys.Key{Ref: "current", Private: priv}), time.Now)
	srv := serveKeys(t, exchangeConfig(priv).Config, unloaded)
	resp := httpGet(t, srv.URL+forawellknown.WBAPath)
	defer closeResponse(t, resp)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("directory of a seat without keys = %d, want 503", resp.StatusCode)
	}
}

func TestForaManifest_LegacyRoutesRemoved(t *testing.T) {
	srv, _ := newTestServer(t)
	for _, path := range []string{
		"/.well-known/jwks.json",
		"/.well-known/cdn-keys.json",
		"/.well-known/fora-exchange.json",
	} {
		resp := httpGet(t, srv.URL+path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 (route should be gone)", path, resp.StatusCode)
		}
		closeResponse(t, resp)
	}
}

// servedOfferWindow fetches the served WBA directory and returns the parsed
// validity window of its single published key.
func servedOfferWindow(t *testing.T, baseURL string) (time.Time, time.Time) {
	t.Helper()
	resp := httpGet(t, baseURL+forawellknown.WBAPath)
	defer closeResponse(t, resp)
	body, _ := io.ReadAll(resp.Body)
	f, err := forawellknown.ParseWBA(body)
	if err != nil {
		t.Fatalf("served WBA directory invalid: %v", err)
	}
	if n := len(f.GetKeys()); n != 1 {
		t.Fatalf("served WBA directory has %d keys, want 1", n)
	}
	k := f.GetKeys()[0]
	nb, err := time.Parse(time.RFC3339, k.GetNotBefore())
	if err != nil {
		t.Fatalf("not_before %q: %v", k.GetNotBefore(), err)
	}
	na, err := time.Parse(time.RFC3339, k.GetNotAfter())
	if err != nil {
		t.Fatalf("not_after %q: %v", k.GetNotAfter(), err)
	}
	return nb, na
}

// TestForaWBA_WindowFollowsTheLastKeyRead is the Exchange's guard against the
// frozen-directory defect: a directory whose window was fixed once would
// eventually publish only a lapsed window while the process stays healthy.
// The window is anchored to when the seat's keys were last read, and the seat
// map reads them again every 30 seconds, so a reread moves it forward. The test
// rereads the keys at a later time and asserts THROUGH THE SERVED ROUTE that
// the window starts one hour (the clock-skew allowance) before that read.
func TestForaWBA_WindowFollowsTheLastKeyRead(t *testing.T) {
	_, edPriv := newKeyPair(t)
	readAt := keyNotBefore
	keys := fixedTenantKeys(t, edPriv, &readAt)
	srv := serveKeys(t, exchangeConfig(edPriv).Config, keys)

	if nb, _ := servedOfferWindow(t, srv.URL); !nb.Equal(keyNotBefore.Add(-time.Hour)) {
		t.Fatalf("initial not_before = %s, want %s (read time minus the clock-skew allowance)",
			nb, keyNotBefore.Add(-time.Hour))
	}
	readAt = keyNotBefore.Add(5 * 365 * 24 * time.Hour)
	if err := keys.Load(t.Context(), wellknownTenant); err != nil {
		t.Fatalf("reread keys: %v", err)
	}
	nb, na := servedOfferWindow(t, srv.URL)
	if !nb.Equal(readAt.Add(-time.Hour)) || !na.Equal(readAt.Add(wellknown.OfferKeyLifetime)) {
		t.Fatalf("window after a reread = [%s, %s], want [%s, %s]", nb, na,
			readAt.Add(-time.Hour), readAt.Add(wellknown.OfferKeyLifetime))
	}
}
