//go:build integration

package transport_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/session"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/account"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/app"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/keystore"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/oauthserver"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/publisher"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/identity/internal/token"
)

// Shared driving harness for the parts of the sign-up flow that end before a
// developer is signed up: client registration, the authorize request and the
// callback's refusals, exercised over HTTP against the real wired server (real
// Postgres + Vault), with the upstream leg faked at the oidcup.Authenticator
// port.

const (
	// The label the fixture's slug generator mints, so f.subdomain names the
	// identity a sign-up in a test provisions.
	flowSlug      = "agent-flow0001"
	flowClientURI = "http://127.0.0.1:5599/callback"

	// flowIssuer is the issuer the fixture configures the auth server with. It is
	// deliberately not the httptest origin the requests go to (127.0.0.1:<port>),
	// so an issuer taken from the request Host instead of the configuration fails
	// every check made against this value.
	flowIssuer = "http://auth.foramcp.org"

	// flowState is the state the downstream client sends at /authorize. A
	// redirect to the client must echo it back.
	flowState = "cli-state"
)

// fakeUpstream stands in for Zitadel: it records the leg parameters /authorize
// hands it and returns canned claims on exchange, checking the nonce the way the
// real verifier would.
type fakeUpstream struct {
	state, nonce, challenge string
	claims                  oidcup.Claims
}

func (f *fakeUpstream) AuthCodeURL(state, nonce, challenge string) string {
	f.state, f.nonce, f.challenge = state, nonce, challenge
	return "https://idp.example/authorize?state=" + url.QueryEscape(state)
}

func (f *fakeUpstream) Exchange(_ context.Context, _, _, nonce string) (oidcup.Claims, error) {
	if nonce != f.nonce {
		return oidcup.Claims{}, oidcup.ErrExchange
	}
	return f.claims, nil
}

// failingUpstream records the leg like the fake but always fails the exchange, so
// a test can drive handleCallback's upstream-failure branch — the one case a
// real, well-behaved Zitadel cannot produce on demand.
//
// It asserts the SAME identity the successful fake does, and returns those claims
// beside the error. That is what makes the negative able to fail. The assertion
// this branch's test makes is noDeveloperProvisioned, which looks the identity up
// by (issuer, subject) — so an upstream asserting nothing means the lookup asks
// for a row with an empty issuer and an empty subject, and no row can carry that.
// Add a leaked SignIn to the upstream-failure branch and the row would land under
// ("", "") while the query kept asking for the stub pair: the leak passes.
//
// handleCallback discards the claims on its error branch, so returning them
// changes nothing that passes today. It only closes the gap between what the
// assertion looks for and what a regression would write.
type failingUpstream struct{ state string }

func (f *failingUpstream) AuthCodeURL(state, _, _ string) string {
	f.state = state
	return "https://idp.example/authorize?state=" + url.QueryEscape(state)
}

func (f *failingUpstream) Exchange(context.Context, string, string, string) (oidcup.Claims, error) {
	return oidcup.Claims{Issuer: stubUpstreamIssuer, Subject: stubUpstreamSubject}, oidcup.ErrExchange
}

type fixedSlug struct{ v string }

func (s fixedSlug) New() (string, error) { return s.v, nil }

type authFixture struct {
	srv    *httptest.Server
	client *http.Client
	tokens *token.Issuer
	devs   *repo.PgxDeveloperRepo
	// cards arranges the card of a developer who already exists, through the
	// production repository rather than the routes, for three reasons. A sign-in
	// through the routes does write a card, but it writes exactly the card a later
	// refused sign-in must leave alone, so a test arranged that way could not tell a
	// rewrite from no change. That sign-in then waits out the agent-address budget
	// (dirready.DefaultBudget, 45 seconds) for the new agent's https address, which
	// nothing here serves, and answers 503. And no route creates an account with an
	// unconfirmed address any more, which is the account these tests stand for.
	cards     *repo.PgxCardRepo
	up        oidcup.Authenticator
	subdomain string
	// drive completes the upstream leg: given the /authorize 302 Location it
	// returns the code + state the client presents to /callback, synthesized by
	// the fake upstream.
	drive func(t *testing.T, authorizeLoc string) (code, state string)
}

// authServerOpts tunes the auth server the fixture wires. The zero value drives
// the everyday flow; the keystore-outage negative overrides keyMount to point
// custody at a mount that does not exist, so every keystore op fails with
// keystore.ErrUnavailable. logger receives the server's log, through the same
// required Logger field cmd/server fills; nil discards it.
type authServerOpts struct {
	keyMount string
	logger   *slog.Logger
}

// buildAuthFixture wires the real server through the production composition root
// (app.Build) with the given upstream authenticator and drive func — so the tests
// drive the exact wiring cmd/server ships, not a hand-rolled subset. Callers pick
// fake vs real upstream; everything else is identical, so the flow assertions are
// shared across tiers.
func buildAuthFixture(
	t *testing.T, up oidcup.Authenticator,
	drive func(t *testing.T, authorizeLoc string) (string, string), opts authServerOpts,
) *authFixture {
	t.Helper()
	ctx := t.Context()
	if err := sharedVault.Reset(ctx); err != nil {
		t.Fatalf("reset vault: %v", err)
	}
	pool := acquireTestDB(t, ctx)

	mount := sharedVault.Mount
	if opts.keyMount != "" {
		mount = opts.keyMount
	}
	store, err := keystore.NewVaultStore(keystore.Config{Client: sharedVault.Client, Mount: mount, Clk: clock.System{}})
	if err != nil {
		t.Fatalf("new vault store: %v", err)
	}
	// devs is read back directly in assertions (the documented tier-2 fallback: a
	// developer's own account row is not something any public surface exposes); the
	// server builds its own repo over the same pool inside app.Build.
	devs := repo.NewDeveloperRepo(pool)
	tokens := newTokenIssuer(t)
	logger := opts.logger
	if logger == nil {
		logger = testutil.DiscardLogger()
	}

	// A deterministic session key keeps the fixture reproducible; the httptest server
	// is plain http, so the issuer is http and cookies are not Secure (the production
	// https-issuer path that requires Secure cookies is covered by oauthserver's own
	// config validation).
	sessionKey := make([]byte, session.KeyLen)
	for i := range sessionKey {
		sessionKey[i] = byte(i + 1)
	}
	handler, _, err := app.Build(app.Config{
		Pool:         pool,
		Keys:         store,
		Logger:       logger,
		BaseDomain:   baseZone,
		DirectoryTTL: publisher.DefaultTTL,
		Clock:        clock.System{},
		Health:       func(context.Context) error { return nil },
		Auth: &app.AuthConfig{
			Issuer:        flowIssuer,
			Upstream:      up,
			SessionKey:    sessionKey,
			Tokens:        tokens,
			Slugs:         fixedSlug{v: flowSlug},
			SecureCookies: false,
		},
		// The FORA adapter is mandatory in app.Build, so it is wired here to keep this
		// fixture faithful to the wiring cmd/server ships. These auth-flow tests never
		// call an MCP tool; the peer URLs are unused placeholders (the FORA client does
		// not dial at construction), so no Broker/Exchange double is needed.
		MCP: &app.MCPConfig{
			BrokerURL: "http://broker.invalid",
		},
	})
	if err != nil {
		t.Fatalf("app.Build: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &authFixture{
		srv: srv, client: newFlowClient(true), tokens: tokens, devs: devs, cards: repo.NewCardRepo(pool),
		up: up, subdomain: flowSlug + "." + baseZone, drive: drive,
	}
}

// The OIDC identity the deterministic fake upstream asserts.
const (
	stubUpstreamIssuer  = "https://idp.example"
	stubUpstreamSubject = "user-1"
)

// noDeveloperProvisioned asserts the flow under test created no developer
// account.
//
// Keyed on the identity the fake upstream asserts, which is known BEFORE the
// flow runs, so a flow that leaked a sign-up would put its row under this key.
//
// TestAuthFlow_CallbackServesUnavailableOnKeystoreOutage is the positive
// control for this exact key: its sign-up reserves the account before custody
// fails, and it finds that row here, so absence in the other tests is a real
// answer rather than a lookup that could never find anything.
func (f *authFixture) noDeveloperProvisioned(t *testing.T) {
	t.Helper()
	f.noDeveloperFor(t, stubUpstreamIssuer, stubUpstreamSubject)
}

// noDeveloperFor asserts that no developer account exists for the identity
// (issuer, subject), the key a sign-up of that identity would write its row under.
func (f *authFixture) noDeveloperFor(t *testing.T, issuer, subject string) {
	t.Helper()
	_, err := f.devs.BySubject(t.Context(), issuer, subject)
	if !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("looking up the developer a completed flow provisions gave %v, want ErrNotFound "+
			"— this flow must provision nothing", err)
	}
}

// fakeUpstreamWith builds the deterministic fake upstream carrying the standard
// developer claims, together with the synthetic drive that ignores the authorize
// Location and returns a canned code with the state the fake recorded at /authorize.
func fakeUpstreamWith() (*fakeUpstream, func(*testing.T, string) (string, string)) {
	up := &fakeUpstream{claims: oidcup.Claims{
		Issuer: stubUpstreamIssuer, Subject: stubUpstreamSubject,
		Email: "dev@acme.example", EmailVerified: true, Name: "Dev One",
	}}
	return up, func(*testing.T, string) (string, string) { return "upstream-code", up.state }
}

// newAuthFixture wires the fixture with the deterministic fake upstream.
func newAuthFixture(t *testing.T) *authFixture {
	up, drive := fakeUpstreamWith()
	return buildAuthFixture(t, up, drive, authServerOpts{})
}

// newFailingUpstreamFixture wires the fixture with an upstream whose exchange
// always fails, for the callback upstream-failure negative.
func newFailingUpstreamFixture(t *testing.T) *authFixture {
	up := &failingUpstream{}
	return buildAuthFixture(t, up, func(*testing.T, string) (string, string) {
		return "upstream-code", up.state
	}, authServerOpts{})
}

// newKeystoreOutageFixture wires the fake-upstream fixture with custody pointed at a
// mount that does not exist, so every keystore op fails with keystore.ErrUnavailable —
// simulating a Vault outage during provisioning without a real Vault fault seam.
func newKeystoreOutageFixture(t *testing.T) *authFixture {
	up, drive := fakeUpstreamWith()
	return buildAuthFixture(t, up, drive, authServerOpts{keyMount: "nonexistent-outage-mount"})
}

// newTokenIssuer builds the access-token signer. Its issuer is flowIssuer, the one
// the auth server is configured with, because cmd/server derives both from the
// same IDENTITY_AUTH_ISSUER value.
func newTokenIssuer(t *testing.T) *token.Issuer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("gen token key: %v", err)
	}
	iss, err := token.NewIssuer(priv, flowIssuer, "https://mcp.foramcp.org", clock.System{})
	if err != nil {
		t.Fatalf("token.NewIssuer: %v", err)
	}
	return iss
}

// --- flow driving helpers ---

// pkceChallenge is the S256 challenge of a fresh verifier.
func pkceChallenge(t *testing.T) string {
	t.Helper()
	verifier, err := oidcup.RandomToken(32)
	if err != nil {
		t.Fatalf("pkce verifier: %v", err)
	}
	return oidcup.Challenge(verifier)
}

// flowResp is the extracted result of one request. The helpers return this rather
// than *http.Response so the body is read and closed in exactly one place (do),
// which also keeps the bodyclose linter satisfied.
type flowResp struct {
	status   int
	location string
	body     []byte
}

// newFlowClient builds a client for the browser side of the flow: redirects are
// surfaced rather than followed, so a test asserts on the 302 itself. withJar
// decides whether the client carries session cookies between requests — the
// fixture's own client does, and the one a stranger test uses does not.
func newFlowClient(withJar bool) *http.Client {
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	if withJar {
		c.Jar, _ = cookiejar.New(nil)
	}
	return c
}

// do issues req as the developer whose session the fixture holds.
func (f *authFixture) do(t *testing.T, req *http.Request) flowResp {
	t.Helper()
	return f.doWith(t, f.client, req)
}

func (f *authFixture) doWith(t *testing.T, client *http.Client, req *http.Request) flowResp {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return flowResp{status: resp.StatusCode, location: resp.Header.Get("Location"), body: body}
}

func (f *authFixture) register(t *testing.T) string {
	t.Helper()
	body := `{"redirect_uris":["` + flowClientURI + `"],"client_name":"Claude Code"}`
	req, _ := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		f.srv.URL+oauthserver.RegisterPath,
		strings.NewReader(body),
	)
	req.Header.Set("Content-Type", "application/json")
	r := f.do(t, req)
	if r.status != http.StatusCreated {
		t.Fatalf("register status = %d, body %s", r.status, r.body)
	}
	var out struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("register decode: %v", err)
	}
	return out.ClientID
}

// startAuthorize sends the downstream client's standard authorization request and
// returns the Location of the 302 that hands the browser to the upstream identity
// provider. /authorize seals the flow cookie just before that redirect, so a
// returned Location means a sign-in has started. A refused request answers 302
// too, but back to the client with an error. A test that took that for a started
// sign-in would fail later, for a reason other than the one it is named for, so a
// 302 back to the client fails here.
func (f *authFixture) startAuthorize(t *testing.T, clientID, redirectURI, challenge string) string {
	t.Helper()
	r := f.getAuthorize(t, url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirectURI},
		"state": {flowState}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
		"scope": {"openid"},
	})
	if r.status != http.StatusFound {
		t.Fatalf("authorize status = %d, want 302", r.status)
	}
	if sameEndpoint(mustParseURL(t, r.location), mustParseURL(t, redirectURI)) {
		t.Fatalf("authorize redirected back to the client (%q) instead of to the upstream identity provider",
			r.location)
	}
	return r.location
}

// authorizeThenCallback starts the sign-in (startAuthorize), completes the
// upstream leg via f.drive and issues the upstream callback, returning the
// callback result (a 302 to /consent, or an error status on upstream failure).
func (f *authFixture) authorizeThenCallback(t *testing.T, clientID, redirectURI, challenge string) flowResp {
	t.Helper()
	code, state := f.drive(t, f.startAuthorize(t, clientID, redirectURI, challenge))
	cb := url.Values{"code": {code}, "state": {state}}
	creq, _ := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		f.srv.URL+oauthserver.CallbackPath+"?"+cb.Encode(),
		nil,
	)
	return f.do(t, creq)
}

// postToken POSTs an arbitrary url-encoded body to /token, so negative tests can drive
// the parse-level and binding-mismatch rejections exchangeToken's fixed body cannot.
func (f *authFixture) postToken(t *testing.T, vals url.Values) flowResp {
	t.Helper()
	req, _ := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		f.srv.URL+oauthserver.TokenPath,
		strings.NewReader(vals.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return f.do(t, req)
}

// getAuthorize GETs /authorize with the given query, so a test does not re-spell the
// request line; startAuthorize sends the standard request, this drives the rejections.
func (f *authFixture) getAuthorize(t *testing.T, params url.Values) flowResp {
	t.Helper()
	req, _ := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		f.srv.URL+oauthserver.AuthorizePath+"?"+params.Encode(),
		nil,
	)
	return f.do(t, req)
}
