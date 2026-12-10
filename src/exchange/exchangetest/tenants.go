//go:build integration

package exchangetest

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/dialaddr"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// ServePublic serves mux behind the Exchange's production public surface, with
// a seat map over pool, and returns a server addressed by the seat hostname
// host.
//
// Every public request selects its seat by Host, and a request to an IP address
// is refused. So the returned server's URL is "http://<host>", and its Client
// dials the test listener whatever host a request names. A suite that serves
// several seats reaches each one by putting that seat's hostname in the URL.
//
// The seat map is reread before every request, so a seat a test seeds after the
// server starts is served from its next request on, as it would be after the
// next reread in production. The production reread interval, the stale-map
// rule and the per-seat checks are tested against a map the test drives
// itself; this harness exists to serve everything else.
func ServePublic(
	t testing.TB, logger *slog.Logger, pool *pgxpool.Pool, mux http.Handler,
	opts runhttp.PublicSurfaceOptions, host string,
) *httptest.Server {
	t.Helper()
	tenants := tenantmap.New(repo.NewTenantListRepo(sqlc.New(pool)), clock.System{}, logger)
	public := transport.WrapPublicSurface(logger, tenants, mux, opts)
	return serve(t, host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := tenants.Load(r.Context()); err != nil {
			http.Error(w, "exchangetest: read seats: "+err.Error(), http.StatusInternalServerError)
			return
		}
		public.ServeHTTP(w, r)
	}))
}

// ServePublicWith is ServePublic over a seat map the test drives itself: its
// clock, its checks and its rereads are the test's, and nothing rereads it
// before a request.
func ServePublicWith(
	t testing.TB, logger *slog.Logger, tenants *tenantmap.Map, mux http.Handler,
	opts runhttp.PublicSurfaceOptions, host string,
) *httptest.Server {
	t.Helper()
	return serve(t, host, transport.WrapPublicSurface(logger, tenants, mux, opts))
}

func serve(t testing.TB, host string, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	// srv's Client connects to srv's listener for every request, whatever host
	// its URL names, so a request can carry a seat's hostname as its Host and
	// still reach the test server.
	tr, err := dialaddr.Transport(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("exchangetest: dial transport: %v", err)
	}
	srv.Client().Transport = tr
	routeHost(host, srv.Listener.Addr().String())
	srv.URL = "http://" + host
	return srv
}

// hostRoutes maps a seat hostname to the listener of the test server last
// started for it. Clients that build their own transport from a URL alone (the
// catalog importer, fora-ingest's client, the console's Exchange client) dial
// through http.DefaultTransport, so that transport consults this map before it
// resolves a name.
var (
	hostRoutesMu   sync.Mutex
	hostRoutes     = map[string]string{}
	installRouting sync.Once
)

// routeHost sends every default-transport dial of host (port 80) to addr. A
// later server for the same host replaces the earlier one, which is what a
// test that restarts its Exchange expects. Any other address dials as usual.
func routeHost(host, addr string) {
	installRouting.Do(func() {
		tr, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			panic("exchangetest: http.DefaultTransport is not an *http.Transport")
		}
		dial := tr.DialContext
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			hostRoutesMu.Lock()
			to, ok := hostRoutes[address]
			hostRoutesMu.Unlock()
			if ok {
				address = to
			}
			return dial(ctx, network, address)
		}
	})
	hostRoutesMu.Lock()
	hostRoutes[net.JoinHostPort(host, "80")] = addr
	hostRoutesMu.Unlock()
	// A kept-alive connection to the previous route would carry the next
	// request there, so the route changes only once those are gone.
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
}

// RouteHost sends every default-transport dial of the seat hostname host to
// front, a test server standing in front of the Exchange (a proxy that drops
// trailers, or holds a push). front reaches the Exchange at ListenerURL, so the
// Host the client sent, and signed, arrives at the Exchange unchanged.
func RouteHost(host string, front *httptest.Server) {
	routeHost(host, front.Listener.Addr().String())
}

// ListenerURL is the address srv listens on, for a test server in front of it
// that must dial it directly rather than by a routed seat hostname.
func ListenerURL(srv *httptest.Server) string {
	return "http://" + srv.Listener.Addr().String()
}
