//go:build integration

package app_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// servedPath is a route that answers 200 to anybody once the hostname's tenant
// is resolved, so its status says only what the tenant middleware decided.
const servedPath = "/static/console.css"

// TestConsole_ServesTheCurrentTenantWithNoCredentialsDirectory runs the
// console as a deployment with one tenant runs it: no credentials directory.
// Its own hostname is resolved through the lookup and keeps its configured
// client; any other hostname is answered 404 without naming the console's.
func TestConsole_ServesTheCurrentTenantWithNoCredentialsDirectory(t *testing.T) {
	f := startConsole(t, verifiedClaims())

	if status := f.statusOn(t, f.currentHost(), servedPath); status != http.StatusOK {
		t.Fatalf("the current hostname = %d, want 200", status)
	}
	current := f.tenantOn(t, f.currentHost())
	if current.Source != tenant.SourceConfiguration || current.ClientID != testClientID ||
		current.ExchangeDomain != testExchangeDomain {
		t.Fatalf("the current tenant is %+v, want its configured client and the lookup's Exchange", current)
	}
	resp := f.doOn(t, secondConsoleHost, "", http.MethodGet, servedPath, nil)
	defer func() { _ = resp.Body.Close() }()
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown hostname = %d, want 404", resp.StatusCode)
	}
	if strings.Contains(body, f.currentHost()) || strings.Contains(body, testExchangeDomain) {
		t.Fatalf("the 404 names another hostname: %s", body)
	}
}

// TestConsole_AnswersUnavailableUntilTheFirstLookup starts the console as it
// starts when the Exchange cannot be reached at boot: the current hostname
// answers 503 until a refresh resolves it. The health check and the key
// directory answer all along.
func TestConsole_AnswersUnavailableUntilTheFirstLookup(t *testing.T) {
	f := launch(t, verifiedClaims(), func(*exchangetest.Options) {}, launchSettings{beforeLookup: true})
	host := f.currentHost()

	if status := f.statusOn(t, host, servedPath); status != http.StatusServiceUnavailable {
		t.Fatalf("before the first lookup = %d, want 503", status)
	}
	for _, open := range []string{"/healthz", "/.well-known/http-message-signatures-directory"} {
		if status := f.statusOn(t, host, open); status != http.StatusOK {
			t.Fatalf("%s before the first lookup = %d, want 200", open, status)
		}
	}
	f.refresh(t)
	if status := f.statusOn(t, host, servedPath); status != http.StatusOK {
		t.Fatalf("after the first lookup = %d, want 200", status)
	}
}

// TestConsole_ServesASecondHostnameOnceItsFileAndLookupResolve walks a second
// hostname through its states: unknown before its file exists, unavailable
// while its lookup is held, served once the refresh resolves it. A later
// refresh of the unchanged file loads nothing again.
func TestConsole_ServesASecondHostnameOnceItsFileAndLookupResolve(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.addSecondTenant(t)
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusNotFound {
		t.Fatalf("before its file = %d, want 404", status)
	}
	f.writeCredentials(t, "second.json", f.secondCredentials(secondClientID, "secret-1"))

	release := f.gate.hold(t, secondConsoleHost)
	done := f.refreshInBackground(t)
	eventually(t, testRefresh, func() bool { return f.statusOn(t, secondConsoleHost, servedPath) != http.StatusNotFound })
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusServiceUnavailable {
		t.Fatalf("with its file and its lookup held = %d, want 503", status)
	}
	release()
	<-done
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusOK {
		t.Fatalf("after the refresh = %d, want 200", status)
	}

	assertSecondTenant(t, f.tenantOn(t, secondConsoleHost))
	loads := f.providers.loaded()
	if len(loads) != 1 || loads[0].clientID != secondClientID ||
		loads[0].redirectURL != f.originOn(secondConsoleHost)+"/auth/callback" {
		t.Fatalf("the clients loaded are %+v, want the second tenant's with its own callback", loads)
	}
	// A refresh that finds the file unchanged loads nothing again.
	f.refresh(t)
	if n := len(f.providers.loaded()); n != 1 {
		t.Fatalf("an unchanged file was loaded %d times", n)
	}
}

// TestConsole_SkipsAnUnusableCredentialsFile rewrites a loaded file without
// its secret, then with an origin that is not an http origin. Each time the
// file is skipped and logged, nothing is loaded, and the hostname keeps
// serving with its last good client. A new unusable file makes no hostname
// known.
func TestConsole_SkipsAnUnusableCredentialsFile(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)

	missing := f.secondCredentials(secondClientID, "")
	notHTTP := f.secondCredentials(secondClientID, "secret-2")
	notHTTP.ConsoleOrigin = "ftp://" + secondConsoleHost
	for i, broken := range []credentialsFile{missing, notHTTP} {
		f.writeCredentials(t, "second.json", broken)
		f.refresh(t)
		if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusOK {
			t.Fatalf("after an unusable rewrite = %d, want 200", status)
		}
		second := f.tenantOn(t, secondConsoleHost)
		if second.ClientID != secondClientID || !strings.Contains(second.LastError, "second.json") {
			t.Fatalf("the second tenant after an unusable rewrite is %+v", second)
		}
		if n := len(f.tenantLogs.Records(t, "console.tenant_file_skipped")); n != i+1 {
			t.Fatalf("skipped-file records = %d, want %d", n, i+1)
		}
	}
	f.writeCredentialsRaw(t, "garbage.json", []byte("not json"))
	f.refresh(t)
	if len(f.providers.loaded()) != 1 {
		t.Fatalf("an unusable file loaded a client: %+v", f.providers.loaded())
	}
	if got := len(f.tenants.Tenants()); got != 2 {
		t.Fatalf("known hostnames = %d, want 2", got)
	}
}

// TestConsole_AFreshIncompleteFileAnswersUnavailable writes a first file for
// the second hostname that cannot be used: one with no secret, then one whose
// scheme differs from the console's public origin. The hostname is known
// without a client, so it answers 503 and its entry names the file, and no
// client is loaded. A complete file then serves it.
func TestConsole_AFreshIncompleteFileAnswersUnavailable(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.addSecondTenant(t)

	otherScheme := f.secondCredentials(secondClientID, "secret-2")
	otherScheme.ConsoleOrigin = "https://" + secondConsoleHost
	for _, broken := range []credentialsFile{f.secondCredentials(secondClientID, ""), otherScheme} {
		f.writeCredentials(t, "second.json", broken)
		f.refresh(t)
		if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusServiceUnavailable {
			t.Fatalf("with only an unusable file = %d, want 503", status)
		}
		second := f.tenantOn(t, secondConsoleHost)
		if second.ClientID != "" || second.Upstream != nil || !strings.Contains(second.LastError, "second.json") {
			t.Fatalf("the second tenant with only an unusable file is %+v", second)
		}
	}
	if len(f.providers.loaded()) != 0 {
		t.Fatalf("an unusable file loaded a client: %+v", f.providers.loaded())
	}
	f.writeCredentials(t, "second.json", f.secondCredentials(secondClientID, "secret-2"))
	f.refresh(t)
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusOK {
		t.Fatalf("after a complete file = %d, want 200", status)
	}
}

// TestConsole_AConflictLoadsNothingNewUntilItClears names one hostname from a
// second file. The hostname keeps the client it had and loads nothing, even
// when its own file changes; once the duplicate is gone, the next refresh
// loads the change. A file naming the current hostname is a conflict too, and
// the current tenant keeps its configured client.
func TestConsole_AConflictLoadsNothingNewUntilItClears(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)

	f.writeCredentials(t, "duplicate.json", f.secondCredentials("console-duplicate", "other"))
	f.writeCredentials(t, "second.json", f.secondCredentials(secondClientID, "secret-2"))
	current := f.secondCredentials("console-current-copy", "copy")
	current.ConsoleOrigin = f.originOn(f.currentHost())
	f.writeCredentials(t, "current.json", current)
	f.refresh(t)

	second := f.tenantOn(t, secondConsoleHost)
	if !slices.Equal(second.Conflict, []string{"duplicate.json", "second.json"}) || second.ClientID != secondClientID {
		t.Fatalf("the conflicted tenant is %+v", second)
	}
	mine := f.tenantOn(t, f.currentHost())
	if !slices.Equal(mine.Conflict, []string{"current.json"}) || mine.ClientID != testClientID {
		t.Fatalf("the current tenant under a conflict is %+v", mine)
	}
	for _, host := range []string{secondConsoleHost, f.currentHost()} {
		if status := f.statusOn(t, host, servedPath); status != http.StatusOK {
			t.Fatalf("%s under a conflict = %d, want 200", host, status)
		}
	}
	if n := len(f.providers.loaded()); n != 1 {
		t.Fatalf("a conflict loaded %d clients, want none beyond the first", n-1)
	}
	if n := len(f.tenantLogs.Records(t, "console.tenant_conflict")); n != 2 {
		t.Fatalf("conflict records = %d, want 2", n)
	}

	f.removeCredentials(t, "duplicate.json")
	f.refresh(t)
	loads := f.providers.loaded()
	if len(loads) != 2 || loads[1].clientID != secondClientID || loads[1].secret != "secret-2" {
		t.Fatalf("after the duplicate is gone, the clients loaded are %+v", loads)
	}
	if second := f.tenantOn(t, secondConsoleHost); second.Conflict != nil {
		t.Fatalf("the conflict did not clear: %+v", second)
	}
}

// TestConsole_AnswersNotFoundForAHostnameNoTenantHas covers a file whose
// hostname no seat has, and a served hostname whose seat later gives its
// console hostname up: both answer 404.
func TestConsole_AnswersNotFoundForAHostnameNoTenantHas(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.writeCredentials(t, "nobody.json", credentialsFile{
		ConsoleOrigin: f.originOn("console.nobody.example"), ClientID: "console-nobody", ClientSecret: "s",
	})
	seatID := f.loadSecond(t)
	if status := f.statusOn(t, "console.nobody.example", servedPath); status != http.StatusNotFound {
		t.Fatalf("a hostname no seat has = %d, want 404", status)
	}
	f.exchange.SetConsoleHostname(t, seatID, "")
	f.refresh(t)
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusNotFound {
		t.Fatalf("a hostname its seat gave up = %d, want 404", status)
	}
	if n := len(f.tenantLogs.Records(t, "console.tenant_not_found")); n < 2 {
		t.Fatalf("not-found records = %d, want at least 2", n)
	}
}

// TestConsole_KeepsTheLastAnswerWhenTheLookupFails holds a resolved
// hostname's lookup past the refresh deadline. The hostname keeps serving with
// its last answer, and the failure is recorded.
func TestConsole_KeepsTheLastAnswerWhenTheLookupFails(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	before := f.tenantOn(t, secondConsoleHost)

	f.gate.hold(t, secondConsoleHost)
	f.refresh(t)
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusOK {
		t.Fatalf("with its lookup failing = %d, want 200", status)
	}
	after := f.tenantOn(t, secondConsoleHost)
	if !after.LookedUpAt.Equal(before.LookedUpAt) || after.ExchangeURL != before.ExchangeURL || after.LastError == "" {
		t.Fatalf("after a failed lookup the tenant is %+v, was %+v", after, before)
	}
	f.tenantLogs.AssertLoggedOnce(t, "console.tenant_lookup_failed", "WARN")
}

// TestConsole_AStalledLookupDoesNotDelayAnotherHostname holds one hostname's
// lookup while another hostname's file is new. The other hostname is served
// before the held one's deadline passes, so well within one interval.
func TestConsole_AStalledLookupDoesNotDelayAnotherHostname(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	const thirdHost = "console.third.example"
	f.addSecondTenant(t)
	f.exchange.AddSeat(t, exchangetest.Seat{Domain: "exchange.third.example", ConsoleHostname: thirdHost})
	f.writeCredentials(t, "second.json", f.secondCredentials(secondClientID, "s"))
	f.writeCredentials(t, "third.json", credentialsFile{
		ConsoleOrigin: f.originOn(thirdHost), ClientID: "console-third", ClientSecret: "s",
	})

	f.gate.hold(t, secondConsoleHost)
	start := time.Now()
	done := f.refreshInBackground(t)
	eventually(t, testRefresh, func() bool { return f.statusOn(t, thirdHost, servedPath) == http.StatusOK })
	select {
	case <-done:
		t.Fatal("the refresh finished before the third hostname was served, so the test proves nothing")
	default:
	}
	if elapsed := time.Since(start); elapsed >= testRefresh/2 {
		t.Fatalf("the third hostname was served after %s, not before the held lookup's deadline", elapsed)
	}
	<-done
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusServiceUnavailable {
		t.Fatalf("the held hostname = %d, want 503", status)
	}
}

// TestConsole_ComparesHostnamesWithoutPortOrCase sends requests whose Host
// differs from the known hostname only in case and in port.
func TestConsole_ComparesHostnamesWithoutPortOrCase(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	f.loadSecond(t)
	for _, host := range []string{"CONSOLE.Second.Example", "console.second.example:1", f.currentHost() + ":9"} {
		if status := f.statusOn(t, host, servedPath); status != http.StatusOK {
			t.Fatalf("Host %q = %d, want 200", host, status)
		}
	}
}

// assertSecondTenant fails the test unless second is the second tenant loaded
// from its file and resolved by the lookup. The key directory is the address
// the lookup answers, unchanged, even though the test Exchange is called over
// http.
func assertSecondTenant(t *testing.T, second tenant.Tenant) {
	t.Helper()
	exchangeURL := "http://" + secondExchangeDomain
	if second.Source != tenant.SourceFile || second.ClientID != secondClientID || second.FileName != "second.json" ||
		second.ExchangeDomain != secondExchangeDomain || second.ExchangeURL != exchangeURL ||
		second.KeyDirectoryURL != "https://"+secondExchangeDomain+forawellknown.WBAPath || second.Status != exchangetest.SeatActive ||
		!strings.HasPrefix(second.FileDigest, "sha256:") {
		t.Fatalf("the second tenant is %+v", second)
	}
}

// loadSecond adds the second tenant, writes its file and refreshes, and fails
// the test unless its hostname is then served. It returns the seat's id.
func (f *consoleFixture) loadSecond(t *testing.T) string {
	t.Helper()
	id := f.addSecondTenant(t)
	f.writeCredentials(t, "second.json", f.secondCredentials(secondClientID, "secret-1"))
	f.refresh(t)
	if status := f.statusOn(t, secondConsoleHost, servedPath); status != http.StatusOK {
		t.Fatalf("the second hostname after its refresh = %d, want 200", status)
	}
	return id
}

// tenantOn reads one hostname's entry from the console's tenant map. There is
// no public read of the map yet; this reads the map the console serves every
// request from.
func (f *consoleFixture) tenantOn(t *testing.T, host string) tenant.Tenant {
	t.Helper()
	got, ok := f.tenants.Current(host)
	if !ok {
		t.Fatalf("the console does not serve %s", host)
	}
	return got
}

// refreshInBackground starts one refresh and returns a channel closed when it
// is done.
func (f *consoleFixture) refreshInBackground(t *testing.T) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.tenants.Refresh(t.Context())
	}()
	t.Cleanup(func() { <-done })
	return done
}

// eventually polls cond until it holds, failing the test after within.
func eventually(t *testing.T, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("the condition did not hold within %s", within)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
