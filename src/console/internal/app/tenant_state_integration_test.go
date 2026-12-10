//go:build integration

package app_test

import (
	"net/http"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/dashboard"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/web"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// What a publisher meets on a tenant that is not active. The console refuses
// nothing itself: it keeps every page readable, and each write shows the
// sentence the Exchange refused it with. The second tenant's publisher saves
// harmonia.example with its terms and publishes its files while the tenant is
// active, but does not check it yet; the operator then moves the tenant to the
// state under test.

// The sentences the Exchange refuses new business with on a tenant in each
// state. The console shows them as they are.
const (
	suspendedSentence = "this Exchange is suspended and accepts no new business"
	pendingSentence   = "this Exchange is not active yet and accepts no new business"
)

// TestTenants_ASuspendedTenantIsReadableAndRefusesWrites suspends the second
// tenant. Its publisher still opens every dashboard page and the domains list
// and sees the saved site; saving a domain, setting terms and checking a
// domain each answer 400 with the Exchange's sentence, and nothing is saved.
func TestTenants_ASuspendedTenantIsReadableAndRefusesWrites(t *testing.T) {
	assertTenantStateRefusesWrites(t, exchangetest.SeatSuspended, suspendedSentence)
}

// TestTenants_APendingTenantRefusesWritesTheSameWay moves the second tenant
// back to pending. Every write is refused the same way, with the Exchange's
// sentence for a tenant that is not active yet.
func TestTenants_APendingTenantRefusesWritesTheSameWay(t *testing.T) {
	assertTenantStateRefusesWrites(t, exchangetest.SeatPending, pendingSentence)
}

// assertTenantStateRefusesWrites is both tests: the second tenant's publisher
// saves a site, the tenant moves to state, the pages stay readable and every
// write shows sentence.
func assertTenantStateRefusesWrites(t *testing.T, state, sentence string) {
	t.Helper()
	f := launch(
		t,
		verifiedClaims(),
		sellingOver(func(*exchangetest.Options) {}),
		launchSettings{
			credentials: true,
		},
		withPages(packagesAnnouncing(map[string]string{secondTenantSite: "http://" + secondExchangeDomain})),
	)
	seatID := f.loadSecond(t)
	b := f.onSecond(t, harmoniaClaims())
	b.registerOnSecond(t)
	b.saveDomain(t, secondTenantSite)
	b.setTerms(t, secondTenantSite, map[string]any{"terms": addDomainTerms()})
	// The site serves its files, so the check below reaches the Exchange's
	// verification rather than stopping at a file the site does not serve.
	b.publishHandedOver(t, secondTenantSite, b.files(t, secondTenantSite))
	sitemap := b.ok(t, web.APIPagePath, map[string]any{"domain": secondTenantSite})["sitemap_url"]
	f.exchange.SetSeatStatus(t, seatID, state)
	f.refresh(t)
	if got := f.tenantOn(t, secondConsoleHost).Status; got != state {
		t.Fatalf("the console sees the second tenant as %q, want %q", got, state)
	}

	for _, path := range []string{
		web.DomainsPath, web.DomainPrefix + secondTenantSite, dashboard.PathOverview,
		dashboard.PathTransactions, dashboard.PathCatalog, dashboard.PathIncome, dashboard.PathIncomeCSV,
	} {
		status, body := b.get(t, path)
		if status != http.StatusOK {
			t.Fatalf("GET %s on a %s tenant = %d: %s", path, state, status, head(body))
		}
		if path == web.DomainsPath || strings.HasPrefix(path, web.DomainPrefix) {
			mustContain(t, path+" on a "+state+" tenant", body, secondTenantSite)
		}
	}

	writes := []struct {
		path string
		body map[string]any
	}{
		{web.APIRegisterPath, map[string]any{"domain": "second-new.example", "cdn": "cloudflare", "content_paths": ""}},
		{web.APITermsPath, map[string]any{"domain": secondTenantSite, "sitemap_url": sitemap, "terms": addDomainTerms()}},
		{web.APICheckPath, map[string]any{"domain": secondTenantSite}},
	}
	for _, w := range writes {
		status, out := b.api(t, w.path, w.body)
		if msg, _ := out["error"].(string); status != http.StatusBadRequest || msg != sentence {
			t.Fatalf("POST %s on a %s tenant = %d %q, want 400 with the Exchange's sentence %q",
				w.path, state, status, msg, sentence)
		}
	}
	sites := b.secondRegistrations(t).Sites
	if len(sites) != 1 || sites[0].Domain != secondTenantSite || sites[0].Active() {
		t.Fatalf("after the refused writes the second tenant holds %+v, want only %s, not verified",
			sites, secondTenantSite)
	}
}
