//go:build integration

package agentreg_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/agentreg"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// The registry suite's fixtures: a frozen clock, a WBA directory origin on
// loopback, the host rewriter that sends a registry's https fetch to it, the
// shared-database registry setup and the no-row assertion.

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time { return c.now }

// fixtureKey describes one Ed25519 key to publish in the unified AGENT
// manifest, with a half-open [validFrom, validUntil) validity window.
type fixtureKey struct {
	kid        string
	pub        ed25519.PublicKey
	validFrom  time.Time
	validUntil time.Time
}

type fixtureOrigin struct {
	server  *httptest.Server
	mu      sync.Mutex
	agentID string
	keys    []fixtureKey
	hits    int64 // WBA-directory fetches served (guarded by mu)
}

func newFixtureOrigin(t *testing.T, agentID string, keys []fixtureKey) *fixtureOrigin {
	t.Helper()
	o := &fixtureOrigin{agentID: agentID, keys: keys}
	o.server = httptest.NewServer(http.HandlerFunc(o.handle))
	t.Cleanup(o.server.Close)
	return o
}

func (o *fixtureOrigin) handle(w http.ResponseWriter, r *http.Request) {
	// After the WBA split the registry discovers a caller's key from its WBA
	// directory (the WBA file carries only keys — no role, no domain).
	if r.URL.Path != forawellknown.WBAPath {
		http.NotFound(w, r)
		return
	}
	o.mu.Lock()
	o.hits++
	keys := append([]fixtureKey(nil), o.keys...)
	o.mu.Unlock()

	// Served as every key directory is: the directory media type and a response
	// signature by each listed key, covering the authority the request named —
	// the agent's own host, which the rewriter keeps in the Host header.
	body := agentWBAJSON(keys)
	signers := make([]helpers.Signer, 0, len(keys))
	for _, k := range keys {
		if priv, ok := privateHalves.Load(string(k.pub)); ok {
			signers = append(signers, testutil.DirectorySigner(priv.(ed25519.PrivateKey)))
		}
	}
	if len(signers) > 0 {
		sig, err := helpers.SignDirectoryResponse(r.Context(), strings.ToLower(r.Host), body, signers,
			1_000_000_000, 4_000_000_000)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		sig.Apply(w.Header())
	}
	w.Header().Set("Content-Type", forawellknown.WBAMediaType)
	_, _ = w.Write(body)
}

// privateHalves maps each generated public key to its private half, so the
// fixture origin can sign its directory response with the keys it lists.
var privateHalves sync.Map

// hitCount returns how many WBA-directory fetches the origin has served, so a
// debounce test can assert a burst of refreshes coalesced into a single fetch.
func (o *fixtureOrigin) hitCount() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hits
}

func (o *fixtureOrigin) setKeys(agentID string, keys []fixtureKey) {
	o.mu.Lock()
	o.agentID = agentID
	o.keys = keys
	o.mu.Unlock()
}

func mustEd25519(t *testing.T) ed25519.PublicKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 gen: %v", err)
	}
	privateHalves.Store(string(pub), priv)
	return pub
}

// hostRewriter routes requests whose URL host is a registered agent identity to
// the test origin serving that agent's manifest. Production fetches the manifest
// from agent_id's own host (ADR-009 D3/D4); the rewriter lets the test bind a
// logical agent_id to an ephemeral httptest server without DNS, mirroring the
// transport harness's registerHost pattern. It trusts the certificate every
// httptest TLS server presents, so a TLS origin answers it as a real one would.
type hostRewriter struct {
	mu      sync.Mutex
	targets map[string]string // agent host → "https://127.0.0.1:port"
}

func newHostRewriter() *hostRewriter { return &hostRewriter{targets: map[string]string{}} }

func (h *hostRewriter) set(host, target string) {
	h.mu.Lock()
	h.targets[host] = target
	h.mu.Unlock()
}

func (h *hostRewriter) RoundTrip(req *http.Request) (*http.Response, error) {
	h.mu.Lock()
	target, ok := h.targets[req.URL.Host]
	h.mu.Unlock()
	if ok {
		t, err := url.Parse(target)
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.URL.Scheme = t.Scheme
		req.URL.Host = t.Host
	}
	return originTransport.RoundTrip(req)
}

// originTransport trusts every testutil.Origin's certificate. It is built once
// and shared, since each client the rewriter could build would be the same.
var originTransport = testutil.Client().Transport

// newTestAgentRepo resets the shared database and returns the agent repository
// over it, the one way these tests reach persistence.
//
// Assertions on the stored row go through this repository: the documented
// fallback tier, because no public read surface (no RPC and no route) exposes an
// agent row's discovery URL or the time it was first registered.
func newTestAgentRepo(t *testing.T) repo.AgentRepo {
	t.Helper()
	return repo.NewAgentRepo(sqlc.New(acquireTestDB(t, context.Background())))
}

// setupRegistry builds the registry over a fresh database and returns it beside
// the repository it writes through, for the assertions on the stored row.
func setupRegistry(t *testing.T, clock agentreg.Clock) (agentreg.Registry, repo.AgentRepo, *hostRewriter) {
	t.Helper()
	return setupRegistryWith(t, clock, 0)
}

// requireNoAgentRow asserts, through the repository production writes with, that
// the registration left no row behind. AgentRepo.ByID reduces the id through
// agentKey before it reaches SQL, the canonicalisation the repo owns so no
// caller has to remember it, so the claim is "no row under the key production
// would have written".
func requireNoAgentRow(t *testing.T, ctx context.Context, agents repo.AgentRepo, agentID, why string) {
	t.Helper()
	if _, err := agents.ByID(ctx, agentID); !errors.Is(err, repo.ErrAgentNotFound) {
		t.Fatalf("a row persists under %q although %s: ByID = %v, want ErrAgentNotFound",
			agentID, why, err)
	}
}

// agentWBAJSON renders a WBA directory (protojson, snake_case) carrying the
// supplied Ed25519 keys. The shared forawellknown producer helpers guarantee the
// JWK shape matches what the consumer library accepts.
func agentWBAJSON(keys []fixtureKey) []byte {
	jwks := make([]*forawellknown.Key, 0, len(keys))
	for _, k := range keys {
		jwks = append(jwks, forawellknown.NewKey(k.pub, k.validFrom, k.validUntil))
	}
	return testutil.MarshalWBA(testutil.WBAFile(jwks...))
}
