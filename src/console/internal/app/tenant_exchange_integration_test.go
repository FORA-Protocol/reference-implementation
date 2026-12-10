//go:build integration

package app_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/dashboard"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/exchangeclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/setup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/web"
)

// Every Exchange call and every generated file follows the tenant of the
// request. The tests run one console serving two tenants in front of one real
// Exchange, which selects the tenant of every call from its Host. The current
// tenant's publisher holds a verified site and a sale; the second tenant's
// publisher registers its own site through the wizard on the second hostname.

// harmoniaClaims is the second tenant's publisher.
func harmoniaClaims() oidcup.Claims {
	return claimsFor("sub-2", "desk@harmonia.example", "Grace")
}

// TestTenants_TheWizardOnTheSecondHostnameCallsTheSecondExchange walks the
// wizard on the second hostname. Every call the console makes for it reaches
// the Exchange under the second tenant's Exchange hostname, and none under the
// current tenant's. Each hostname then lists only its own publisher's site,
// and the offer preview on the second hostname names the second Exchange.
func TestTenants_TheWizardOnTheSecondHostnameCallsTheSecondExchange(t *testing.T) {
	f, _ := startTwoTenants(t)
	from := len(f.exchange.Calls())
	b := f.onSecond(t, harmoniaClaims())
	b.addSecondSite(t)
	preview := b.ok(t, web.APITermsPreviewPath, map[string]any{
		"page_url": "https://" + secondTenantSite + "/articles/x", "terms": addDomainTerms(),
	})
	assertCalledOnly(t, f.consoleCalls(from), secondExchangeDomain,
		consoleapi.PathListRegistrations, consoleapi.PathRegisterPublisher, consoleapi.PathPreflightDomain,
		consoleapi.PathRegisterDomain, consoleapi.PathSetDomainTerms, consoleapi.PathCheckDomain)

	offer := offerText(t, preview)
	mustContain(t, "the offer on the second hostname", offer, secondExchangeDomain)
	mustNotContain(t, "the offer on the second hostname", offer, testExchangeDomain)
	mustContain(t, "the second hostname's domains", b.get2(t, web.DomainsPath), secondTenantSite)
	mustNotContain(t, "the second hostname's domains", b.get2(t, web.DomainsPath), "stoa.example")
	mustContain(t, "the current hostname's domains", f.get2(t, web.DomainsPath), "stoa.example")
	mustNotContain(t, "the current hostname's domains", f.get2(t, web.DomainsPath), secondTenantSite)
}

// TestTenants_EachHostnamesFilesNameItsOwnExchange downloads a site's files
// from its page on each hostname. The second hostname's discovery document
// attests the payee to the second Exchange only, and its edge settings name
// the second Exchange and its key directory. The current hostname's files
// name the current Exchange and nothing of the second. No file carries a key.
func TestTenants_EachHostnamesFilesNameItsOwnExchange(t *testing.T) {
	f, _ := startTwoTenants(t)
	b := f.onSecond(t, harmoniaClaims())
	b.addSecondSite(t)

	second := downloadAll(t, b, secondTenantSite)
	assertNamesExchange(t, "the second hostname's files", second, b.publisherID,
		secondExchangeDomain, testExchangeDomain)
	current := downloadAll(t, f, "stoa.example")
	assertNamesExchange(t, "the current hostname's files", current, f.publisherID,
		testExchangeDomain, secondExchangeDomain)
}

// TestTenants_AnEdgePackageBuiltForTheOtherExchangeIsReported checks two
// saved sites on the second hostname before either serves its discovery
// document. The package in front of harmonia.example announces the second
// Exchange and is reported deployed. The one in front of misbuilt.example
// announces the current tenant's Exchange, which from the second hostname is
// another exchange, and is reported so.
func TestTenants_AnEdgePackageBuiltForTheOtherExchangeIsReported(t *testing.T) {
	f, _ := startTwoTenants(t)
	b := f.onSecond(t, harmoniaClaims())
	b.registerOnSecond(t)
	for site, want := range map[string]string{secondTenantSite: "deployed", misbuiltSite: "other_exchange"} {
		b.saveDomain(t, site)
		b.setTerms(t, site, map[string]any{"terms": addDomainTerms()})
		if out := b.check(t, site); task(t, out, "package")["state"] != want {
			t.Fatalf("the package in front of %s is reported %v on the second hostname, want %s", site, out, want)
		}
	}
}

// TestTenants_AnotherPublishersIDIsNotFound makes a call on the current
// tenant, with the console's own client, that names another publisher's id:
// it saves a domain under the second person's payee. The Exchange answers not
// found, and neither person holds the domain afterwards.
func TestTenants_AnotherPublishersIDIsNotFound(t *testing.T) {
	f, _ := startTwoTenants(t)
	other := f.otherPerson(t, otherClaims())
	other.registerBusiness(t)

	terms := exchangeclient.Terms{PricingModel: "free", PermittedFunctions: []string{"search"}}
	_, err := f.xclient.RegisterDomain(t.Context(), exchangeclient.NewSite{
		Actor: actorFor(f.claims), PublisherID: other.publisherID, Domain: "foreign.example",
		CDN: "cloudflare", Terms: &terms,
	})
	var xe *exchangeclient.Error
	if !errors.As(err, &xe) || xe.Kind != consoleapi.ErrorKindNotFound {
		t.Fatalf("a save naming another publisher's id answered %v, want not_found", err)
	}
	for who, regs := range map[string]exchangeclient.Registrations{"mine": f.mine(t), "theirs": other.mine(t)} {
		for _, s := range regs.Sites {
			if s.Domain == "foreign.example" {
				t.Fatalf("%s hold the domain the refused save named", who)
			}
		}
	}
}

// TestTenants_TheCurrentPublisherStartsEmptyOnTheSecondHostname signs the
// current tenant's publisher in on the second hostname. They have no business
// there, so the console opens the business step. Registering makes a new,
// empty publisher on the second tenant; their publisher and site on the
// current tenant are as they were.
func TestTenants_TheCurrentPublisherStartsEmptyOnTheSecondHostname(t *testing.T) {
	f, _ := startTwoTenants(t)
	before := f.mine(t)
	b := f.onSecond(t, f.claims)

	assertSteps(t, "the second hostname", b.openWizard(t), businessSteps)
	b.registerOnSecond(t)
	if b.publisherID == before.PublisherID {
		t.Fatalf("the second tenant answered the current tenant's publisher %q", b.publisherID)
	}
	if sites := b.secondRegistrations(t).Sites; len(sites) != 0 {
		t.Fatalf("the new publisher on the second tenant holds %v", sites)
	}
	after := f.mine(t)
	if after.PublisherID != before.PublisherID || len(after.Sites) != 1 || after.Sites[0].Domain != "stoa.example" {
		t.Fatalf("the current tenant's registrations changed: %+v, were %+v", after, before)
	}
}

// TestTenants_TheCurrentTenantsRecordsAreNotFoundOnTheSecondHostname is the
// current tenant's publisher on the second hostname, with a publisher there,
// opening their own transaction, resource and domain from the current tenant
// by identifier. Each answers the not-found page. The income export narrowed
// to the current tenant's domain is the empty report, the answer for any
// domain the publisher holds no listing under, and the second hostname's
// lists show none of the current tenant's rows.
func TestTenants_TheCurrentTenantsRecordsAreNotFoundOnTheSecondHostname(t *testing.T) {
	f, sale := startTwoTenants(t)
	resources := allResources(t, f)
	if len(resources) == 0 {
		t.Fatal("the current tenant lists no resource to ask for")
	}
	b := f.onSecond(t, f.claims)
	b.registerOnSecond(t)

	for _, path := range []string{
		dashboard.PathTransactions + "/" + sale.TransactionID,
		dashboard.PathCatalog + "/" + url.PathEscape(resources[0].ResourceID),
		web.DomainsPath + "/stoa.example",
		web.DomainsPath + "/stoa.example/files/" + setup.FileManifest,
	} {
		body := b.status(t, path, http.StatusNotFound)
		mustNotContain(t, path+" on the second hostname", body, sale.TransactionID, "resource_owner_id")
	}
	export := b.get2(t, dashboard.PathIncomeCSV+"?domain=stoa.example")
	mustContain(t, "the income export of stoa.example on the second hostname", export, "\nTotal,0,")
	for _, path := range []string{
		dashboard.PathOverview, dashboard.PathTransactions, dashboard.PathCatalog, dashboard.PathIncome, web.DomainsPath,
	} {
		mustNotContain(t, path+" on the second hostname", b.get2(t, path),
			sale.TransactionID, resources[0].ResourceID, "stoa.example")
	}
}

// TestTenants_ADomainOfTheCurrentTenantIsTakenOnTheSecondHostname has another
// person on the second hostname ask about, save and check stoa.example, which
// the current tenant's publisher holds. The lookup says it is taken, the save
// is refused with the Exchange's domain_taken sentence, the check finds no
// such domain of theirs, and the current tenant's listing is unchanged.
func TestTenants_ADomainOfTheCurrentTenantIsTakenOnTheSecondHostname(t *testing.T) {
	f, _ := startTwoTenants(t)
	before := f.mine(t)
	b := f.onSecond(t, harmoniaClaims())
	b.registerOnSecond(t)

	if out := b.ok(t, web.APILookupPath, map[string]any{"domain": "stoa.example"}); out["taken"] != true {
		t.Fatalf("the lookup of a domain the current tenant holds: %v, want taken", out)
	}
	status, out := b.api(t, web.APIRegisterPath, map[string]any{
		"domain": "stoa.example", "cdn": "cloudflare", "content_paths": "",
	})
	if msg, _ := out["error"].(string); status != http.StatusBadRequest ||
		!strings.Contains(msg, "registered to another publisher") {
		t.Fatalf("saving the current tenant's domain = %d: %v", status, out)
	}
	if status, out := b.api(t, web.APICheckPath, map[string]any{"domain": "stoa.example"}); status != http.StatusNotFound {
		t.Fatalf("checking the current tenant's domain = %d: %v", status, out)
	}
	if sites := b.secondRegistrations(t).Sites; len(sites) != 0 {
		t.Fatalf("the refused claim saved %v on the second tenant", sites)
	}
	after := f.mine(t)
	if !reflect.DeepEqual(after.Sites, before.Sites) {
		t.Fatalf("the current tenant's listing changed: %+v, was %+v", after.Sites, before.Sites)
	}
}

// TestTenants_TheSameEmailWithAnotherSubjectHasNoBusiness signs in on the
// second hostname as a person with the current publisher's email and another
// subject. They have no business on the second tenant nor on the current one,
// and none of the current publisher's records opens for them.
func TestTenants_TheSameEmailWithAnotherSubjectHasNoBusiness(t *testing.T) {
	f, sale := startTwoTenants(t)
	lookalike := claimsFor("sub-lookalike", f.claims.Email, f.claims.Name)
	b := f.onSecond(t, lookalike)

	assertSteps(t, "the lookalike on the second hostname", b.openWizard(t), businessSteps)
	if b.secondRegistrations(t).Registered || f.registrationsOf(t, lookalike).Registered {
		t.Fatal("a person with the same email and another subject has a business")
	}
	for _, path := range []string{
		dashboard.PathTransactions + "/" + sale.TransactionID,
		web.DomainsPath + "/stoa.example",
		web.DomainsPath + "/stoa.example/files/" + setup.FileManifest,
	} {
		_, body := b.get(t, path)
		mustNotContain(t, path+" for the lookalike", body, sale.TransactionID, "resource_owner_id", `"stoa.example"`)
	}
}

// downloadAll downloads every file the page of domain links, on f's hostname.
func downloadAll(t *testing.T, f *consoleFixture, domain string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, m := range rePageLink.FindAllStringSubmatch(f.get2(t, web.DomainsPath+"/"+domain), -1) {
		files[m[1][strings.LastIndex(m[1], "/")+1:]] = f.get2(t, m[1])
	}
	if files[setup.FileManifest] == "" || files[setup.FileEdgeConfig] == "" {
		t.Fatalf("the page of %s links %v, want its discovery document and edge settings", domain, files)
	}
	return files
}

// assertNamesExchange fails the test unless the files attest publisherID to
// the Exchange hostname exchange only, and the edge settings name that
// Exchange and its key directory. other must appear in no file, and no file
// may carry a key.
func assertNamesExchange(t *testing.T, what string, files map[string]string, publisherID, exchange, other string) {
	t.Helper()
	manifest := []byte(files[setup.FileManifest])
	if owner, _, err := setup.ManifestReadsBack(manifest, exchange); err != nil || owner != publisherID {
		t.Fatalf("%s: the discovery document attests %q to %s (%v), want %q", what, owner, exchange, err, publisherID)
	}
	if owner, _, _ := setup.ManifestReadsBack(manifest, other); owner != "" {
		t.Fatalf("%s: the discovery document attests %q to %s", what, owner, other)
	}
	var edge map[string]any
	if err := json.Unmarshal([]byte(files[setup.FileEdgeConfig]), &edge); err != nil {
		t.Fatalf("%s: the edge settings do not parse: %v", what, err)
	}
	if edge["EXCHANGE_URL"] != "http://"+exchange ||
		edge["EXCHANGE_WBA_URL"] != "https://"+exchange+forawellknown.WBAPath {
		t.Fatalf("%s: the edge settings name %v and %v, want %s and its key directory",
			what, edge["EXCHANGE_URL"], edge["EXCHANGE_WBA_URL"], exchange)
	}
	for name, body := range files {
		mustNotContain(t, what+": "+name, body, "//"+other, `"`+other+`"`)
		assertNoKey(t, name, body)
	}
}
