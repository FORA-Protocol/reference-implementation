//go:build integration

package app_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/session"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/app"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/exchangeclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// noLogin is a login provider nobody signs in through: the key directory is
// open, so these tests never reach the sign-in routes.
type noLogin struct{}

func (noLogin) AuthCodeURL(_, _, _ string) string { return testIssuer + "/authorize" }

func (noLogin) Exchange(context.Context, string, string, string) (oidcup.Claims, error) {
	return oidcup.Claims{}, nil
}

func (noLogin) LogoutURL(string) string { return "" }

func (noLogin) Issuer() string { return testIssuer }

// startConsoleAt builds the console on the given clock and serves it. The
// Exchange client points at an address nothing listens on, because the key
// directory never calls the Exchange.
func startConsoleAt(t *testing.T, clk clock.Clock) *httptest.Server {
	t.Helper()
	pool := acquireTestDB(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("console ed25519 gen: %v", err)
	}
	client, err := exchangeclient.New(exchangeclient.Config{
		BaseURL:    "https://exchange.example",
		Directory:  "https://console.example",
		SigningKey: priv,
	})
	if err != nil {
		t.Fatalf("exchange client: %v", err)
	}
	key := make([]byte, session.KeyLen)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("session key: %v", err)
	}
	// The tenant map is never refreshed: the key directory answers before any
	// tenant lookup has succeeded, because the Exchange verifies the lookup
	// itself against this directory.
	tenants, err := tenant.New(tenant.Config{
		PublicOrigin: "https://console.example", Upstream: noLogin{}, ExchangeURL: "https://exchange.example",
		Lookup: client.LookupTenant, Logger: testutil.DiscardLogger(),
		NewUpstream: func(context.Context, string, string, string) (tenant.Upstream, error) {
			return nil, errors.New("this console loads no credentials file")
		},
	})
	if err != nil {
		t.Fatalf("tenant map: %v", err)
	}
	handler, err := app.Build(app.Config{
		Tenants:       tenants,
		Logger:        testutil.DiscardLogger(),
		Accounts:      repo.NewAccountRepo(sqlc.New(pool)),
		Upstream:      noLogin{},
		PublicOrigin:  "https://console.example",
		SecureCookies: true,
		SessionKey:    key,
		Clk:           clk,
		Exchange:      client,
		SigningKey:    priv,
	})
	if err != nil {
		t.Fatalf("build console: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// fetchDirectory reads the console's key directory over HTTP and parses it the
// way a verifier does.
func fetchDirectory(t *testing.T, base string) *forawellknown.WBAFile {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+app.DirectoryPath, http.NoBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET directory: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET directory: status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read directory: %v", err)
	}
	f, err := forawellknown.ParseWBA(raw)
	if err != nil {
		t.Fatalf("parse directory: %v", err)
	}
	return f
}

// sdkSelectsThePublishedKey checks that the SDK's selector, reading f at now,
// selects the key the console publishes. That selection is what a verifier of
// the console's signatures makes when it reads this directory.
func sdkSelectsThePublishedKey(t *testing.T, f *forawellknown.WBAFile, now time.Time) {
	t.Helper()
	pub, err := resolvers.ActiveEd25519Key(f, now)
	if err != nil {
		t.Fatalf("at %s the SDK selects none of the directory's %d keys: %v",
			now.Format(time.RFC3339), len(f.GetKeys()), err)
	}
	published, err := forawellknown.PublicKey(f.GetKeys()[0])
	if err != nil {
		t.Fatalf("decode the published key: %v", err)
	}
	if !pub.Equal(published) {
		t.Fatalf("at %s the SDK selects a key other than the one the console publishes",
			now.Format(time.RFC3339))
	}
}

// TestKeyDirectory_WindowMovesWithTheClock checks what the Exchange depends on
// to keep trusting a long-running console: the published key is active at
// every instant the console is up, not only in the ninety days after start-up.
// Both fetches go through the console's public route; the clock is the only
// thing the test moves.
func TestKeyDirectory_WindowMovesWithTheClock(t *testing.T) {
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	clk := clock.NewDeterministic(start)
	srv := startConsoleAt(t, clk)

	sdkSelectsThePublishedKey(t, fetchDirectory(t, srv.URL), clk.Now())

	// Past the ninety-day window the start-up document declared. A document
	// stamped once would now carry only a lapsed key.
	clk.Advance(91 * 24 * time.Hour)
	f := fetchDirectory(t, srv.URL)
	sdkSelectsThePublishedKey(t, f, clk.Now())
	notAfter, err := time.Parse(time.RFC3339, f.GetKeys()[0].GetNotAfter())
	if err != nil {
		t.Fatalf("not_after: %v", err)
	}
	if !notAfter.After(clk.Now()) {
		t.Fatalf("not_after %s is not after now %s", notAfter, clk.Now())
	}
}
