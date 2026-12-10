//go:build integration

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/auth"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// The two fakes the tenant map is tested against, beside the harness: the
// login provider of every file-sourced client, and a gate in front of the
// Exchange that holds one hostname's lookup. Both are part of the harness.

// fakeProviders is the login provider behind every file-sourced client: one
// fake upstream per client id, built when the console loads a file naming that
// id, redirecting back to the redirect address the console gave it.
type fakeProviders struct {
	t      *testing.T
	claims oidcup.Claims

	mu       sync.Mutex
	byClient map[string]*fakeUpstream
	loads    []providerLoad
}

// providerLoad is one client the console loaded: what a provider's discovery
// was run for.
type providerLoad struct {
	clientID, secret, redirectURL string
}

func (p *fakeProviders) newUpstream(_ context.Context, clientID, secret, redirectURL string) (tenant.Upstream, error) {
	stub := startProviderStub(p.t, strings.TrimSuffix(redirectURL, auth.CallbackPath))
	up := &fakeUpstream{
		claims: p.claims, issuer: testIssuer, clientID: clientID,
		authorizeBase: stub + "/authorize", endSessionBase: stub + "/end_session",
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byClient[clientID] = up
	p.loads = append(p.loads, providerLoad{clientID: clientID, secret: secret, redirectURL: redirectURL})
	return up, nil
}

// loaded is every client the console has loaded, in order.
func (p *fakeProviders) loaded() []providerLoad {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]providerLoad(nil), p.loads...)
}

// lookupGate stands in front of the Exchange and can hold the tenant lookup of
// one console hostname until the test releases it or the call's deadline
// passes. Every other call passes straight through.
type lookupGate struct {
	next http.RoundTripper
	mu   sync.Mutex
	held map[string]chan struct{}
}

// hold holds every lookup of host from now on. The returned function releases
// them; it is also run when the test ends.
func (g *lookupGate) hold(t *testing.T, host string) (release func()) {
	t.Helper()
	ch := make(chan struct{})
	g.mu.Lock()
	g.held[host] = ch
	g.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			g.mu.Lock()
			delete(g.held, host)
			g.mu.Unlock()
			close(ch)
		})
	}
	t.Cleanup(release)
	return release
}

func (g *lookupGate) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path != consoleapi.PathTenantLookup || r.Body == nil {
		return g.next.RoundTrip(r)
	}
	raw, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	var body consoleapi.TenantLookupRequest
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	g.mu.Lock()
	ch := g.held[body.ConsoleHostname]
	g.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	out := r.Clone(r.Context())
	out.Body = io.NopCloser(bytes.NewReader(raw))
	return g.next.RoundTrip(out)
}
