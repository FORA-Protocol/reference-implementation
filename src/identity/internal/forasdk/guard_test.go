package forasdk_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/forasdk"
)

// TestGuardedLegs_DialUnderTheSSRFGuard is the armed-guard proof for the four
// legs whose destination this service does not choose: the two account RPCs,
// the usage report and the content fetch.
//
// An agent names the Exchange an account call or a report goes to, that
// Exchange's manifest names the endpoint, and an offer names the delivery URL a
// fetch reads. The client is built with this package's own transports passed to
// the SDK, and the SDK still composes its own guard over them on each of these
// legs. So none of those transports lets one of these legs reach a loopback
// plain-http peer, which is the shape of every peer the identity MCP fixture
// runs.
//
// The client is built by the production constructor in its default posture, so
// the guard is armed. This test cannot live beside the tool tests: the fixture
// they share disarms the guard for its loopback peers before the code under
// test is built.
//
// The endpoint resolver is a stub returning the peer directly. A real one would
// fetch a manifest first and be refused there, and the refusal would look
// identical while saying nothing about the RPC that follows -- which is the leg
// this test is for.
//
// Each leg is aimed at a plain-http peer and at an https peer, both on
// loopback, so both guards are seen to refuse (see guardedPeerKinds). The
// ZERO-REQUEST half is the load-bearing one: an unguarded transport still fails
// here for other reasons, so an error-only assertion passes either way.
func TestGuardedLegs_DialUnderTheSSRFGuard(t *testing.T) {
	for name, call := range map[string]func(context.Context, *forasdk.Client, *httptest.Server) error{
		"register": func(ctx context.Context, c *forasdk.Client, peer *httptest.Server) error {
			_, err := c.Register(ctx, &forav1.RegisterRequest{
				Ver: helpers.ProtocolVersion, Exchange: peer.Listener.Addr().String(),
			})
			return err
		},
		"account status": func(ctx context.Context, c *forasdk.Client, peer *httptest.Server) error {
			_, err := c.AccountStatus(ctx, &forav1.GetAccountStatusRequest{
				Ver: helpers.ProtocolVersion, Exchange: peer.Listener.Addr().String(),
			})
			return err
		},
		"usage report": func(ctx context.Context, c *forasdk.Client, peer *httptest.Server) error {
			_, err := c.ReportUsage(ctx, &forav1.UsageReport{
				Ver: helpers.ProtocolVersion, Exchange: peer.Listener.Addr().String(),
				IdempotencyKey: "r-guarded", TransactionId: "tx-guarded",
				Usage: &forav1.Usage{ConsumedQuantity: 1},
			})
			return err
		},
		"content fetch": func(ctx context.Context, c *forasdk.Client, peer *httptest.Server) error {
			fetch, err := c.ContentSession(ctx)
			if err != nil {
				return err
			}
			_, err = fetch(ctx, peer.URL+"/content")
			return err
		},
	} {
		for kind, peerKind := range guardedPeerKinds {
			t.Run(name+"/"+kind, func(t *testing.T) {
				peer := &recordingPeer{}
				srv := peerKind.start(peer)
				t.Cleanup(srv.Close)

				cfg := completeConfig(t)
				cfg.Endpoints = fixedEndpoint{endpoint: srv.URL}
				client, err := forasdk.New(cfg)
				if err != nil {
					t.Fatalf("forasdk.New: %v", err)
				}

				// The peer's host:port IS the exchange domain. The SDK re-checks that an
				// advertised endpoint sits on the host AND port that advertised it, so a
				// domain and an endpoint that disagree are refused at routing -- before
				// any transport is reached, which would make this test pass while
				// measuring nothing.
				peerKind.refused(t, call(context.Background(), client, srv), srv)
				if got := peer.calls.Load(); got != 0 {
					t.Errorf("the peer was dialled %d times; the guard must refuse before the "+
						"request leaves, and a signed request that arrives anywhere has already "+
						"disclosed what it carries", got)
				}
			})
		}
	}
}

// guardedPeerKinds are the two loopback peers a leg is aimed at, each with the
// guard that must refuse it. A plain-http peer is the identity MCP fixture's
// shape, and the scheme guard refuses it before any dial. An https peer passes
// the scheme guard, so the address guard is the one left to refuse the dial.
var guardedPeerKinds = map[string]struct {
	start   func(http.Handler) *httptest.Server
	refused func(testing.TB, error, *httptest.Server)
}{
	"plain http": {
		start: httptest.NewServer,
		refused: func(tb testing.TB, err error, _ *httptest.Server) {
			tb.Helper()
			testutil.AssertSchemeGuardRefusal(tb, err, "http")
		},
	},
	"https": {
		start:   httptest.NewTLSServer,
		refused: testutil.AssertAddressGuardRefusal,
	},
}

// recordingPeer answers nothing and counts what reached it. Counting is the
// whole job: the assertion is that this handler never runs.
type recordingPeer struct{ calls atomic.Int64 }

func (p *recordingPeer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	p.calls.Add(1)
	w.WriteHeader(http.StatusOK)
}

// fixedEndpoint resolves every domain to one origin, so the dial the guard has
// to refuse is reached without a manifest fetch standing in front of it.
type fixedEndpoint struct{ endpoint string }

func (f fixedEndpoint) ResolveEndpoint(context.Context, string) (string, error) {
	return f.endpoint, nil
}
