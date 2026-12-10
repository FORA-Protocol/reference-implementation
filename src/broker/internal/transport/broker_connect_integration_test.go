//go:build integration

package transport_test

// Connect+RFC9421 harness for the fora.v1.BrokerService/Resolve endpoint.
// This file owns the REAL harness
// helpers the broker resolve integration suite drives through — a real
// http.ServeMux with the generated Connect handler, wrapped in the production
// RFC 9421 httpsig.Middleware + RequestIDMiddleware, served via
// httptest.NewServer, and exercised with forav1connect.NewBrokerServiceClient
// over the canonical forahttpsig signing transport. The shape is modeled on the
// Exchange harness (src/exchange/internal/transport/integration_helper_test.go:
// startExchangeServer / newSigningTransport / connect.WithGRPC client).
//
// Round-trip honesty: every leg is a genuine PROTOCOL round-trip — Connect
// client → real RFC 9421 signature → real httpsig middleware → the registered
// Connect handler → the shared h.resolve business core → toDiscoveryResponse → the
// typed DiscoveryResponse the client decodes. No raw DB/internal-state access is
// used to arrange or assert; the mockExchange (a true external, mocked at the
// adapter boundary) is the only mock.
//
// The proof tests that originally lived here (Licensed / BudgetExhausted /
// NoCaller / Impersonation) were folded into resolve_integration_test.go during
// the MIGRATE slice — that suite now drives the SAME Connect surface
// with equal-or-richer typed assertions, so only the harness helpers remain
// here.

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect"
	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	foraconnect "github.com/FORA-Protocol/protocol/gen/go/fora/v1/forav1connect"
	"github.com/FORA-Protocol/protocol/sdk/go/connectserver"
	"github.com/FORA-Protocol/protocol/sdk/go/core"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	audiencetest "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/foraaudience/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/foraauth"
	rwtestutil "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/replay"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/transport"
)

// harnessBrokerDomain is the identity this harness's Broker publishes, and what
// the recipient check compares an addressed request against. It is the Broker's
// twin of the Exchange harness's own domain constant, and a reserved .test name
// so it can never resolve to a real party.
const harnessBrokerDomain = "broker.fora.test"

// brokerConnectFixture bundles the in-process server, the underlying base
// transport that signing clients chain onto, the SDK static resolver (so
// negative-path tests can register additional caller keys via resolver.Put),
// and the mockExchange whose call counters pin the absence of upstream side
// effects.
type brokerConnectFixture struct {
	server   *httptest.Server
	base     http.RoundTripper
	resolver *helpers.StaticKeyResolver
	exchange *mockExchange
}

// startBrokerConnectServer reconstructs the Broker's public HTTP surface the way
// production buildBrokerMux does (cmd/server/main.go): it registers the generated
// Connect handler for fora.v1.BrokerService via connectserver.NewBrokerServiceHandler
// (which wraps request-id + RFC 9421 verify + protovalidate interceptors) and
// serves it via httptest. The wiring mirrors production so the test exercises the
// SAME middleware chain (ADR-008 D1 parity; Testing Doctrine pt9).
//
// callerPub seeds the resolver so the SIGNED happy/refusal paths verify;
// negative-path tests register extra keys via fx.resolver.Put after start.
func startBrokerConnectServer(t *testing.T, fx *fixture, callerPub ed25519.PublicKey) *brokerConnectFixture {
	t.Helper()

	// The SDK resolver keys by RFC 9421 keyid — an RFC 7638 thumbprint after
	// the WBA split — not by the caller's directory identity, so none is taken.
	resolver := helpers.NewStaticKeyResolver(
		map[string]ed25519.PublicKey{rwtestutil.MustThumbprint(t, callerPub): callerPub},
	)
	replayStore := replay.NewCoreAdapter(replay.NewMemoryStore(time.Now))
	// Built by the function production builds it with, not by a list assembled
	// here. Hand-assembling it is how the two came apart: this list omitted the
	// recipient check production mounts, while the comment above it said the set
	// was production's "no more, no less". Nothing failed, because no
	// agent-facing BrokerService request names a recipient — so the gap was
	// invisible right up to the day an RPC gains one.
	svrOpts, err := transport.BrokerMountOptions(
		resolver, replayStore, audiencetest.MustInterceptor(t, harnessBrokerDomain),
	)
	if err != nil {
		t.Fatalf("broker mount options: %v", err)
	}
	// connectserver.NewBrokerServiceHandler wraps request-id (outermost) → RFC 9421
	// verify middleware → connect interceptors (protovalidate).
	connectPath, connectHandler := connectserver.NewBrokerServiceHandler(
		transport.NewBrokerConnectHandler(fx.resolveHandler, fx.purchase),
		svrOpts...,
	)
	mux := http.NewServeMux()
	mux.Handle(connectPath, connectHandler)
	// RequestID middleware is built into connectserver; wrapping the WHOLE mux
	// again mirrors production run(), which routes every route through
	// WrapPublicSurface (request-id + URL normalization). Default options: the
	// proxy-trust opt-in is off, matching a directly-exposed broker.
	// The FIXTURE's logger, not a second discard instance: RequestIDMiddleware
	// (inside WrapPublicSurface) is what attaches the request-scoped logger the
	// handler writes through, so this is the only place a test can observe the
	// records the service emits while serving a request.
	server := httptest.NewServer(transport.WrapPublicSurface(fx.logger, mux, runhttp.PublicSurfaceOptions{}))
	t.Cleanup(server.Close)

	base := server.Client().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return &brokerConnectFixture{server: server, base: base, resolver: resolver, exchange: fx.exchange}
}

// signingBrokerJSONClient is signingBrokerClient's Connect-JSON twin: it drives
// the SAME signed RFC 9421 transport but over the Connect protocol with the
// ProtoJSON codec (connect.WithProtoJSON) rather than gRPC/proto framing, and
// returns the capture so a test can inspect the raw JSON response the server's
// codec produced. JSON is the wire the EmitUnpopulated codec governs (gRPC/proto
// always carries every field), so the wire-shape parity assertion must go over
// JSON to observe it — the gRPC client used elsewhere cannot.
func signingBrokerJSONClient(
	base http.RoundTripper, baseURL, keyID string, priv ed25519.PrivateKey,
) (foraconnect.BrokerServiceClient, *testutil.CaptureBody) {
	cap := &testutil.CaptureBody{Base: brokerSigningTransport(base, keyID, priv)}
	client := &http.Client{Transport: cap}
	return foraconnect.NewBrokerServiceClient(client, baseURL, connect.WithProtoJSON()), cap
}

// brokerSigningTransport builds the canonical FORA signing transport
// (sdk/go/core.NewSigningTransport) over base: it signs every /fora.* call under
// the Web Bot Auth profile with keyID's directory as the Signature-Agent member
// — keyID itself when it is an origin, https://<keyID> for a bare host — and
// priv's RFC 7638 thumbprint as the RFC 9421 keyid, under the profile's longest
// window, five minutes. Shared by both the gRPC and JSON client builders so the
// signing setup lives once.
func brokerSigningTransport(base http.RoundTripper, keyID string, priv ed25519.PrivateKey) http.RoundTripper {
	thumb, err := helpers.Thumbprint(priv.Public().(ed25519.PublicKey))
	if err != nil {
		panic(err)
	}
	signer, err := helpers.NewEd25519Signer(thumb, priv)
	if err != nil {
		panic(err)
	}
	return core.NewSigningTransport(
		signer, base,
		core.WithSignPredicate(foraauth.IsFORAProcedure),
		core.WithSignatureAgent(agentOriginOf(keyID)),
		core.WithWindow(core.ClockWindow(time.Now, helpers.MaxSignatureLifetime)),
	)
}

// agentOriginOf is the Signature-Agent member a test caller named by directory
// signs with: directory itself when it carries a scheme, https://<directory>
// for a bare host.
func agentOriginOf(directory string) string {
	if strings.Contains(directory, "://") {
		return directory
	}
	return "https://" + directory
}

// newBrokerKeyPair generates a fresh Ed25519 keypair for a caller.
func newBrokerKeyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 gen: %v", err)
	}
	return pub, priv
}

// signingBrokerClient builds a BrokerService Connect client whose transport
// signs every /fora.* call with keyID/priv using the canonical FORA RFC 9421
// signing transport (sdk/go/core.NewSigningTransport). connect.WithGRPC matches
// the Exchange precedent that demonstrably passes on the identical httptest shape.
func signingBrokerClient(
	base http.RoundTripper,
	baseURL, keyID string,
	priv ed25519.PrivateKey,
) foraconnect.BrokerServiceClient {
	client := &http.Client{Transport: brokerSigningTransport(base, keyID, priv)}
	return foraconnect.NewBrokerServiceClient(client, baseURL, connect.WithGRPC())
}

// ---------------------------------------------------------------------------
// Local helpers shared by the broker resolve integration suite
// (resolve_integration_test.go), which drives the typed *forav1.DiscoveryResponse
// the Connect client decodes.

func assertConnectCodeLocal(t *testing.T, err error, want connect.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %v, got nil", want)
	}
	if got := connect.CodeOf(err); got != want {
		t.Fatalf("code = %v, want %v (err: %v)", got, want, err)
	}
}

// assertBrokerErrorDetail fails unless err is a *connect.Error carrying a typed
// proto *forav1.ErrorDetail whose Domain equals wantDomain. This pins the
// ADR-019 fault contract: a broker resolve fault travels as a Connect
// transport error carrying a typed ErrorDetail (read here through the generated
// SDK type, exactly as the Exchange suite reads it via assertDenialReason),
// never as a free-text fora.broker.error ext key. Broker faults are the generic
// transport class, so the detail carries Message+Domain with NO reason oneof
// (per the proto ErrorDetail comment). Modeled on
// src/exchange/internal/transport/integration_helper_test.go:assertDenialReason.
func assertBrokerErrorDetail(t *testing.T, err error, wantDomain string) {
	t.Helper()
	ed := brokerErrorDetail(t, err)
	if got := ed.GetDomain(); got != wantDomain {
		t.Fatalf("ErrorDetail.Domain = %q, want %q", got, wantDomain)
	}
}

// brokerErrorDetail returns the typed *forav1.ErrorDetail carried on a broker
// Connect fault, so the three assert* helpers below (Domain-only,
// metadata-field, metadata-absent) each layer their own check on one named
// read.
//
// The walk itself is testutil.SingleErrorDetail, shared with the exchange
// assertions, so both services hold their envelopes to the same contract:
// EXACTLY one detail. Every FORA fault builds its envelope in one place, so a
// second detail means two builders ran over the same error. This wrapper adds
// only the nil-error message. The detail is read through the public Connect
// error envelope (Testing Doctrine pt9 — never past the transport).
func brokerErrorDetail(t *testing.T, err error) *forav1.ErrorDetail {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	return testutil.SingleErrorDetail(t, err)
}

// assertBrokerErrorField fails unless err is a *connect.Error carrying a typed
// proto *forav1.ErrorDetail whose Domain is the broker AND whose
// metadata[key] == want. This pins the ADR-019 §1 obligation for the broker
// Connect sink: a broker input-validation reject carries its offending field
// (or other machine-readable axis) as TYPED ErrorDetail.metadata, NEVER baked
// into the non-authoritative Message string. It is the broker mirror of the
// exchange's assertReportRejectionField in
// src/exchange/internal/transport/integration_assert_test.go, and a
// metadata-aware sibling of assertBrokerErrorDetail above (Domain-only). The
// detail is read through the public Connect error envelope (Testing Doctrine
// pt9 — never past the transport boundary).
func assertBrokerErrorField(t *testing.T, err error, key, want string) {
	t.Helper()
	ed := brokerErrorDetail(t, err)
	if got := ed.GetDomain(); got != brokerServiceDomainWant {
		t.Fatalf("ErrorDetail.Domain = %q, want %q", got, brokerServiceDomainWant)
	}
	if got := ed.GetMetadata()[key]; got != want {
		t.Fatalf("ErrorDetail.metadata[%q] = %q, want %q (metadata=%v)",
			key, got, want, ed.GetMetadata())
	}
}

// assertBrokerErrorMetadataAbsent fails unless err is a *connect.Error carrying a
// typed *forav1.ErrorDetail whose Domain is the broker AND whose metadata map is
// empty/absent. It is the negative control for the metadata ride: a fault with no
// single offending field (Internal/Upstream/Unauthenticated) must NOT stamp any
// metadata key, proving the ride is conditional and not a blanket stamp.
func assertBrokerErrorMetadataAbsent(t *testing.T, err error) {
	t.Helper()
	ed := brokerErrorDetail(t, err)
	if got := ed.GetDomain(); got != brokerServiceDomainWant {
		t.Fatalf("ErrorDetail.Domain = %q, want %q", got, brokerServiceDomainWant)
	}
	if md := ed.GetMetadata(); len(md) != 0 {
		t.Fatalf("expected empty/absent metadata on a non-field fault, got %v", md)
	}
}

// brokerServiceDomainWant is the ErrorDetail.Domain every broker fault stamps
// (mirrors the production brokerServiceDomain const). Declared in the test
// package so the metadata assertions do not import an unexported production
// const.
const brokerServiceDomainWant = "fora.v1.BrokerService"
