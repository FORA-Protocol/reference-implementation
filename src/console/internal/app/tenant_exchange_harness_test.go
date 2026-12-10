//go:build integration

package app_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/pagefetch"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/exchangeclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/web"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// The fixture of the tests about two tenants: a console serving the current
// tenant and the second one, and the browsers that use it on the second
// tenant's hostname.

// secondTenantSite is the domain the second tenant's publisher registers.
// misbuiltSite is one whose edge package was built for the current tenant's
// Exchange.
const (
	secondTenantSite = "harmonia.example"
	misbuiltSite     = "misbuilt.example"
)

// packagesAnnouncing is deployedPackage on every site, where the package in
// front of a site in exchanges also announces the Exchange it sells through,
// as a package does in the X-FORA-Exchange header of its refusal.
func packagesAnnouncing(exchanges map[string]string) scriptedProber {
	p := deployedPackage()
	inner := p.answer
	p.answer = func(rawURL, userAgent string) (pagefetch.Probe, error) {
		probe, err := inner(rawURL, userAgent)
		if exchange := exchanges[hostOf(rawURL)]; exchange != "" && probe.Header.Get("X-Content-Rules") != "" {
			probe.Header = probe.Header.Clone()
			probe.Header.Set("X-FORA-Exchange", exchange)
		}
		return probe, err
	}
	return p
}

// startTwoTenants is a console serving both tenants, in front of an Exchange
// that sells on the current tenant. The fixture's person is signed in on the
// current hostname with stoa.example verified there and one sale made on it.
// opts adjust the console further, such as the network its sites are behind.
func startTwoTenants(t *testing.T, opts ...option) (*consoleFixture, exchangetest.Sale) {
	t.Helper()
	pages := withPages(packagesAnnouncing(map[string]string{
		"stoa.example":   "http://" + testExchangeDomain,
		secondTenantSite: "http://" + secondExchangeDomain,
		misbuiltSite:     "http://" + testExchangeDomain,
	}))
	f := launch(t, verifiedClaims(), sellingOver(func(*exchangetest.Options) {}),
		launchSettings{credentials: true}, append([]option{pages}, opts...)...)
	f.loadSecond(t)
	f.signIn(t)
	requireVerified(t, addDomain(t, f))
	return f, sell(t, f.exchange.Buyer(t), "/articles/own")
}

// onSecond is a new browser on the second tenant's console hostname, signed
// in there as claims. Its requests carry the second hostname as their Host,
// so the console serves them as the second tenant's.
func (f *consoleFixture) onSecond(t *testing.T, claims oidcup.Claims) *consoleFixture {
	t.Helper()
	b := &consoleFixture{
		server:   &httptest.Server{URL: f.originOn(secondConsoleHost), Listener: f.server.Listener},
		client:   newBrowserTo(t, f.server.Listener.Addr().String()),
		exchange: f.exchange, xclient: f.xclient, upstream: f.secondUpstream(t), claims: claims,
		tenants: f.tenants, tenantLogs: f.tenantLogs, credentials: f.credentials,
		gate: f.gate, providers: f.providers,
	}
	// The sign-in goes through the second tenant's own login client, which
	// returns to the second hostname, so the session cookie is set there.
	b.signIn(t)
	return b
}

// secondUpstream is the fake provider of the second tenant's login client.
func (f *consoleFixture) secondUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	f.providers.mu.Lock()
	defer f.providers.mu.Unlock()
	up := f.providers.byClient[secondClientID]
	if up == nil {
		t.Fatal("the second tenant's login client is not loaded")
	}
	return up
}

// secondCtx is a context carrying the second tenant, so a read made with the
// console's own client goes to the second tenant's Exchange hostname, as the
// console's own calls on that hostname do.
func (f *consoleFixture) secondCtx(t *testing.T) context.Context {
	t.Helper()
	return tenant.NewContext(t.Context(), f.tenantOn(t, secondConsoleHost))
}

// secondRegistrations is what the Exchange holds for the fixture's person on
// the second tenant, read the way the console reads it there.
func (f *consoleFixture) secondRegistrations(t *testing.T) exchangeclient.Registrations {
	t.Helper()
	regs, err := f.xclient.ListRegistrations(f.secondCtx(t), actorFor(f.claims))
	if err != nil {
		t.Fatalf("read back the second tenant's registrations: %v", err)
	}
	return regs
}

// registerOnSecond is the business step on the second hostname. It records
// the payee the step answered with, which must be the one the second tenant's
// Exchange now lists for this person.
func (f *consoleFixture) registerOnSecond(t *testing.T) {
	t.Helper()
	out := f.ok(t, web.APIPublisherPath, map[string]any{"display_name": "Harmonia Records"})
	f.publisherID, _ = out["publisher_id"].(string)
	if listed := f.secondRegistrations(t).PublisherID; f.publisherID == "" || f.publisherID != listed {
		t.Fatalf("the business step answered payee %q, and the second tenant lists %q", f.publisherID, listed)
	}
}

// addSecondSite walks the whole wizard for harmonia.example on the second
// hostname, publishes the discovery document the last step hands over, and
// fails the test unless the check then verifies it.
func (f *consoleFixture) addSecondSite(t *testing.T) {
	t.Helper()
	f.registerOnSecond(t)
	f.saveDomain(t, secondTenantSite)
	f.setTerms(t, secondTenantSite, map[string]any{"terms": addDomainTerms()})
	f.publishHandedOver(t, secondTenantSite, f.files(t, secondTenantSite))
	requireVerified(t, f.check(t, secondTenantSite))
}

// consoleCalls is every call the Exchange received from position from on,
// leaving out the tenant lookups, which the refresh makes at the configured
// Exchange address and no request does.
func (f *consoleFixture) consoleCalls(from int) []exchangetest.Call {
	var out []exchangetest.Call
	for _, c := range f.exchange.Calls()[from:] {
		if c.Path != consoleapi.PathTenantLookup {
			out = append(out, c)
		}
	}
	return out
}

// assertCalledOnly fails the test unless every call is to the Exchange
// hostname host, and at least one call is to each path in paths.
func assertCalledOnly(t *testing.T, calls []exchangetest.Call, host string, paths ...string) {
	t.Helper()
	seen := map[string]bool{}
	for _, c := range calls {
		if !strings.EqualFold(hostOnly(c.Host), host) {
			t.Fatalf("a call to %s carried the Host %q, want %s", c.Path, c.Host, host)
		}
		seen[c.Path] = true
	}
	for _, p := range paths {
		if !seen[p] {
			t.Fatalf("no call to %s was made; the calls were %v", p, calls)
		}
	}
}

// assertNoKey fails the test if a file looks like it carries key material.
func assertNoKey(t *testing.T, name, body string) {
	t.Helper()
	for _, marker := range []string{"PRIVATE KEY", "BEGIN EC", "BEGIN RSA", `"d":`} {
		if strings.Contains(body, marker) {
			t.Fatalf("%s carries what looks like key material (%q)", name, marker)
		}
	}
}
