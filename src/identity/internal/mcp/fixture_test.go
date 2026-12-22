//go:build integration

package mcp_test

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/session"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/app"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/dirready"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore"
	identitymcp "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/mcp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/publisher"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/signup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/token"
)

const (
	baseZone  = "foramcp.org"
	authIssue = "http://auth.foramcp.org"
	// tokenAudience is what tokens are minted for and what the endpoint
	// advertises as its protected-resource identifier.
	tokenAudience = "http://auth.foramcp.org/mcp"

	agentSlug   = "agent-one"
	otherSlug   = "agent-two"
	tokenTTL    = 10 * time.Minute
	dialTimeout = 10 * time.Second
)

// fixture is one fully-wired identity service with the MCP adapter mounted,
// fronted by real HTTP, talking to FORA peers that enforce the production
// signature gate.
type fixture struct {
	srv    *httptest.Server
	tokens *token.Issuer
	broker *foraPeer
	// exchange is the agents' home Exchange — the one this service is CONFIGURED
	// with, where register and status go.
	exchange *foraPeer
	// issuer is a SECOND, unrelated Exchange: the one that issued an offer and so
	// the one a usage report must reach. It is deliberately not the configured
	// home Exchange, because that is the whole property fora_report has to hold —
	// a report follows the offer, not our configuration. With one peer standing in
	// for both, a regression that ignored the offer's exchange entirely and posted
	// to the configured URL would land on the same server and pass.
	issuer *foraPeer
	trust  *helpers.StaticKeyResolver
	keys   *keystore.VaultStore
	signUp *signup.Service
	// published is the directory publisher the server built and serves agents'
	// directories from.
	published *publisher.Service
	clk       clock.Clock
	// pool is the service's own database handle, kept so a test can close it and
	// drive a store outage through the tools. On the two account legs the only
	// thing behind it is the note store — the bearer is a signed token and the
	// signing key comes from Vault — so closing it fails exactly the note reads
	// and writes and nothing else.
	pool *pgxpool.Pool
	// logs holds what the service recorded, for the cases where the record IS the
	// property: a failure the agent is told one thing about and the operator
	// another can only be checked by reading both halves.
	logs *testutil.LogCapture
}

// newFixture builds the service through the production composition root
// (app.Build), so these tests drive the wiring cmd/server ships rather than a
// hand-assembled subset.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newBoundedFixture(t, nil)
}

// peerSet is the FORA doubles a config hook may need to name.
//
// The hook runs after the peers exist and before the service is built, which is
// the only window in which their ephemeral 127.0.0.1 ports can be written into
// the configuration. A setting that names an Exchange — the deployment's
// allowlist — cannot be expressed without them.
type peerSet struct {
	broker   *foraPeer
	exchange *foraPeer
	issuer   *foraPeer
}

// newBoundedFixture is newFixture with a hook on the adapter's config, so a test
// can drive the CALL-scoped bounds — the batch budget and the call deadline — at
// values small enough to reach. Both of those govern agent-facing reason tokens
// that no test could produce while the limits were compiled-in constants.
//
// It fails the test on a configuration the service refuses. Use buildFixture
// where the refusal IS the property under test.
func newBoundedFixture(t *testing.T, mut func(*app.MCPConfig, peerSet)) *fixture {
	t.Helper()
	f, err := buildFixture(t, mut)
	if err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	return f
}

// buildFixture is newBoundedFixture returning the composition root's error
// instead of failing on it.
//
// It exists because some settings are refused at START-UP, and a fixture that
// could only succeed cannot drive that. The refusal is the service's real
// behaviour on a misconfiguration, so it is asserted through the same
// production root as everything else rather than by unit-testing the parser and
// assuming the wiring calls it.
func buildFixture(t *testing.T, mut func(*app.MCPConfig, peerSet)) (*fixture, error) {
	t.Helper()
	openLoopbackLegs(t)
	ctx := t.Context()
	if err := sharedVault.Reset(ctx); err != nil {
		t.Fatalf("reset vault: %v", err)
	}
	pool := acquireTestDB(t, ctx)

	// The signature window and the token clock both run on the SYSTEM clock: the
	// signature's expires is judged by the peers' verifier and the token's exp by
	// the MCP SDK middleware, and neither offers a hook to override time.Now.
	// A frozen clock would mint credentials that are born expired.
	clk := clock.Clock(clock.System{})

	store, err := keystore.NewVaultStore(keystore.Config{
		Client: sharedVault.Client, Mount: sharedVault.Mount, Clk: clk,
	})
	if err != nil {
		t.Fatalf("new vault store: %v", err)
	}

	trust := newTrustStore()
	broker := newFORAPeer(t, trust)
	exchange := newFORAPeer(t, trust)
	issuer := newFORAPeer(t, trust)

	tokens, err := token.NewIssuer(newTokenKey(t), authIssue, tokenAudience, clk)
	if err != nil {
		t.Fatalf("token.NewIssuer: %v", err)
	}

	mcpCfg := &app.MCPConfig{
		BrokerURL: broker.URL(),
		// No Exchange is configured, and there is nowhere left to configure one.
		// Each peer is reached by the domain a tool call names, resolved through
		// the manifest that peer serves about itself — which is why every peer
		// here publishes one. Every peer is served over https.
	}
	if mut != nil {
		mut(mcpCfg, peerSet{broker: broker, exchange: exchange, issuer: issuer})
	}

	// Captured rather than discarded, for every test rather than a variant that
	// opts in. What a service records is part of what it does, and a capture the
	// suite always holds is what lets a test assert it without a second fixture
	// shape to keep in step with this one.
	logs, logger := testutil.NewLogCapture()

	handler, published, err := app.Build(app.Config{
		Pool:         pool,
		Keys:         store,
		Logger:       logger,
		BaseDomain:   baseZone,
		DirectoryTTL: publisher.DefaultTTL,
		Clock:        clk,
		Health:       func(context.Context) error { return nil },
		Auth: &app.AuthConfig{
			Issuer:     authIssue,
			Upstream:   stubUpstream{},
			SessionKey: fixedSessionKey(),
			Tokens:     tokens,
		},
		MCP: mcpCfg,
	})
	if err != nil {
		return nil, err
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	f := &fixture{
		srv: srv, tokens: tokens, broker: broker, exchange: exchange, issuer: issuer,
		trust: trust, keys: store, logs: logs, pool: pool, published: published, clk: clk,
	}
	f.signUp = f.newSignUp(t, f.signUpConfig(signup.RandomSlugGen{}, f.addressCheck(t, f.srv, 0)))
	return f, nil
}

// signUpConfig is the provisioning service's wiring over the fixture's real
// stores, minting slugs from slugs and checking addresses with check.
func (f *fixture) signUpConfig(slugs signup.SlugGen, check signup.AddressAwaiter) signup.Config {
	return signup.Config{
		Keys:        f.keys,
		Cards:       repo.NewCardRepo(f.pool),
		Developers:  repo.NewDeveloperRepo(f.pool),
		Slugs:       slugs,
		Invalidator: f.published,
		Addresses:   check,
		Clock:       f.clk,
		BaseDomain:  baseZone,
	}
}

// newSignUp builds the provisioning service from cfg.
func (f *fixture) newSignUp(t *testing.T, cfg signup.Config) *signup.Service {
	t.Helper()
	signUp, err := signup.New(cfg)
	if err != nil {
		t.Fatalf("signup.New: %v", err)
	}
	return signUp
}

// addressCheck is sign-up's address check, reading through a TLS front that
// forwards every agent name to front, with the given budget (zero is the
// default).
func (f *fixture) addressCheck(t *testing.T, front *httptest.Server, budget time.Duration) *dirready.Checker {
	t.Helper()
	check, err := dirready.New(dirready.Config{
		Client: testutil.TLSFrontClient(t, front.Listener.Addr().String()), Clock: f.clk, Budget: budget,
	})
	if err != nil {
		t.Fatalf("dirready.New: %v", err)
	}
	return check
}

// registerArgsAt is a well-formed fora_register call at exchange.
//
// One invariant, stated once: the arguments are past every LOCAL check — the
// domain is a bare one this deployment permits, and the payload satisfies the
// schema the peers publish. So a refusal a test observes came from the Exchange
// rather than from the tool layer, and a success reached the Exchange rather
// than stopping short of it. Written inline at each call site, that invariant is
// carried by nothing, and an edit to one map can turn a test about an Exchange's
// refusal into a test about a local pre-check with no assertion noticing.
func registerArgsAt(exchange string) map[string]any {
	return map[string]any{
		"exchange": exchange,
		"fields":   map[string]any{"company_name": "Acme GmbH"},
	}
}

// registerArgs is registerArgsAt at the fixture's own Exchange, which is where
// every test registers except the two that deliberately name one peer while
// contrasting it with another. Those two write the expansion out and say why.
func registerArgs(t *testing.T, f *fixture) map[string]any {
	t.Helper()
	return registerArgsAt(f.exchange.Domain(t))
}

// agent is one provisioned developer: the subdomain that identifies it, and the
// bearer token that authenticates it to the MCP endpoint.
type agent struct {
	Subdomain  string
	Thumbprint string
	Token      string
}

// claimsFor is the upstream identity provision signs subject in with.
func claimsFor(subject string) oidcup.Claims {
	return oidcup.Claims{
		Issuer:        "https://idp.example",
		Subject:       subject,
		Email:         subject + "@acme.example",
		EmailVerified: true,
		Name:          "Dev " + subject,
	}
}

// provision creates a developer identified upstream by subject and publishes its
// active key to the peers' trust store so a signature it makes verifies there. The
// subdomain is whatever sign-up minted — the test reads it back rather than
// dictating it, because the mapping from OIDC identity to subdomain is the
// service's to make.
func (f *fixture) provision(t *testing.T, subject string) agent {
	t.Helper()
	ctx := t.Context()
	subdomain, err := f.signUp.SignIn(ctx, claimsFor(subject))
	if err != nil {
		t.Fatalf("sign in %s: %v", subject, err)
	}
	key, err := f.keys.Active(ctx, subdomain)
	if err != nil {
		t.Fatalf("active key %s: %v", subdomain, err)
	}
	f.trust.Put(key.Ref.Thumbprint, key.Public)

	raw, err := f.tokens.Mint(subdomain, tokenTTL)
	if err != nil {
		t.Fatalf("mint token %s: %v", subdomain, err)
	}
	return agent{Subdomain: subdomain, Thumbprint: key.Ref.Thumbprint, Token: raw}
}

// connect opens an MCP session over Streamable HTTP as a, exactly as an external
// client would: a real initialize handshake and real tools/call requests over the
// wire, not an in-process call to a handler.
func (f *fixture) connect(t *testing.T, bearer string) *mcpsdk.ClientSession {
	t.Helper()
	return f.connectVia(t, bearerTransport{token: bearer}, "")
}

// connectVia is connect over a caller-supplied round tripper, for a test that
// needs to set or observe headers on each HTTP request of the session, at the
// given MCP protocol version. An empty version is the client's latest, which
// opens with server/discover; a legacy version opens with initialize.
func (f *fixture) connectVia(t *testing.T, rt http.RoundTripper, version string) *mcpsdk.ClientSession {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-agent", Version: "1"}, nil)
	transport := &mcpsdk.StreamableClientTransport{
		Endpoint:   f.srv.URL + identitymcp.EndpointPath,
		HTTPClient: &http.Client{Transport: rt, Timeout: dialTimeout},
	}
	ctx, cancel := context.WithTimeout(t.Context(), dialTimeout)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect as bearer: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// bearerTransport attaches the bearer to every MCP request.
type bearerTransport struct {
	token string
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(clone)
}

// stubUpstream stands in for the OIDC provider. Sign-in is arranged through the
// signup service directly, so the upstream is never actually driven here; the auth
// server simply requires one to be wired.
type stubUpstream struct{}

func (stubUpstream) AuthCodeURL(string, string, string) string { return authIssue }

func (stubUpstream) Exchange(context.Context, string, string, string) (oidcup.Claims, error) {
	return oidcup.Claims{}, oidcup.ErrExchange
}

func newTokenKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate token key: %v", err)
	}
	return priv
}

func fixedSessionKey() []byte {
	key := make([]byte, session.KeyLen)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return key
}

// systemClock is the wall clock the credentials in these tests are judged
// against; see the note in newFixture on why nothing here freezes time.
func systemClock() clock.Clock { return clock.System{} }

// openLoopbackLegs opens the SDK's two environment opt-outs for one fixture, so
// the service reaches its peers: httptest servers on loopback speaking plain
// http.
//
// This is the one Go fixture that sets them to reach its peers, and it is exempt
// by path in the SSRF opt-out guard (internal/guards/test_switch_guard_test.go).
// The reason is in the SDK, not here. The SDK's Go client builds its own guarded
// transport for the offer-derived RPC pool (the account RPCs and the usage
// report) and for the content fetch, and it takes no caller-supplied transport
// for those legs, only a base it composes the guard over. So no client a test
// injects can reach a loopback peer on those legs, and the switches stay until
// the SDK or the placement of these tests changes. The refusal on each of those
// legs, with the service's own transports passed in, is pinned by
// TestGuardedLegs_DialUnderTheSSRFGuard in src/identity/internal/forasdk; that
// the SDK has no other transport slot on them is read from its source. Every
// other Go test that reaches a peer injects a client built for the test
// instead. Outside the Go
// tests, the e2e compose files, docker-compose.e2e.yml among them, still set
// both variables on their services, until the stack reaches every peer over TLS
// by a real-shaped name.
//
// It runs for EVERY fixture rather than for the tests that happen to need it,
// and before app.Build, because the SDK reads both variables when it constructs
// a guarded transport. t.Setenv scopes them to one test and restores them
// after, and it is why no test that builds a fixture may be parallel.
func openLoopbackLegs(t *testing.T) {
	t.Helper()
	t.Setenv("SKIP_SSRF", "1")
	t.Setenv("ALLOW_INSECURE", "1")
}

// armAddressGuard undoes openLoopbackLegs's address opt-out for one test, so the
// service it builds dials under the SDK's address guard as a deployment does.
// Plain http stays permitted, so a refusal can only be the address guard's. It
// must run before app.Build, inside the fixture's configuration hook.
func armAddressGuard(t *testing.T) {
	t.Helper()
	t.Setenv("SKIP_SSRF", "")
}
