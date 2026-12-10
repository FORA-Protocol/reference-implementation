package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"
	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	rwtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/signing"
)

// TestBrokerMux_DirectoryAdvertisesTheRevocationRouteItServes walks the discovery
// leg a verifier walks, through the same wrapped mux run() serves: the key
// directory names the revocation_url buildBrokerMux derives from the Broker's
// origin, written out here as the address it must be, and the path of that URL
// answers with the Broker's revocation list. With no revocation file that list
// is the epoch-dated, nothing-revoked baseline.
func TestBrokerMux_DirectoryAdvertisesTheRevocationRouteItServes(t *testing.T) {
	t.Parallel()
	handler := minimalBrokerMux(t)
	get := func(path string) (int, string, []byte) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes()
	}
	list := rwtestutil.AdvertisedRevocationList(t, get, minimalBrokerOrigin+revocationRoute, "application/json")
	if asOf := list.GetAsOf().AsTime(); !asOf.Equal(time.Unix(0, 0)) || len(list.GetRevoked()) != 0 {
		t.Fatalf("served list: as_of %s, revoked %v; want the epoch baseline with nothing revoked",
			asOf, list.GetRevoked())
	}
}

// TestBrokerDirectory_SDKResolverPollsTheAdvertisedList serves the Broker's mux
// over TLS and resolves its identity key with the pinned SDK's key-directory
// resolver, the one the Exchange uses for the Broker's keys, told to require the
// revocation list. The key resolves only after the resolver has read the list at
// the advertised revocation_url. With the key's thumbprint in the operator's
// revocation file, the file run() hands the mux from BROKER_REVOCATION_FILE, a
// fresh resolver refuses it as revoked. The resolver fetches through the test
// server's own client, the client the Exchange passes in production being the
// guarded one; no address guard is switched off.
//
// The protocol module's main branch removes RequireRevocation and always requires
// a list the directory names to be read; at that re-pin the option goes and the
// assertions stay.
func TestBrokerDirectory_SDKResolverPollsTheAdvertisedList(t *testing.T) {
	t.Parallel()
	signer := mustCoSigner(t)
	thumbprint := rwtestutil.MustThumbprint(t, signer.PublicKey())

	srv := brokerOverTLS(t, signer, "")
	if err := resolveRequiringRevocation(t, srv, thumbprint); err != nil {
		t.Fatalf("resolve the Broker's key: %v; want the key, read under its revocation list", err)
	}

	revocations := testfile.Write(t, "revocations.json", rwtestutil.MarshalRevocation(time.Now().UTC(), thumbprint))
	srv = brokerOverTLS(t, signer, revocations)
	if err := resolveRequiringRevocation(t, srv, thumbprint); !errors.Is(err, resolvers.ErrKeyRevoked) {
		t.Fatalf("resolve the revoked key: %v; want resolvers.ErrKeyRevoked", err)
	}
}

// brokerOverTLS serves the minimal Broker mux, signed by signer and serving
// revocationFile at its revocation route, over TLS. Its origin is the server's
// own https origin, as run() hands the mux BROKER_PUBLIC_ORIGIN, so the
// revocation_url buildBrokerMux derives names this server. The handler is in
// place before the server starts.
func brokerOverTLS(t *testing.T, signer *signing.CoSigner, revocationFile string) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	d := minimalBrokerDeps(t)
	d.origin = "https://" + srv.Listener.Addr().String()
	d.signer = signer
	d.revocationFile = revocationFile
	srv.Config.Handler = wrappedBrokerMux(t, d)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// resolveRequiringRevocation resolves keyID in the key directory srv serves,
// with a fresh SDK resolver that requires the directory's revocation list.
func resolveRequiringRevocation(t *testing.T, srv *httptest.Server, keyID string) error {
	t.Helper()
	resolver := resolvers.NewWBAKeyResolver(resolvers.WBAKeyResolverOptions{
		HTTP:              srv.Client(),
		RequireRevocation: true,
		Logger:            testutil.DiscardLogger(),
	})
	_, err := resolver.Resolve(helpers.WithSignatureAgent(t.Context(), srv.URL), keyID)
	return err
}
