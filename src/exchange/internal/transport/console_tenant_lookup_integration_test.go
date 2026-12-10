//go:build integration

package transport_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/transport"
)

// The console's seat lookup: the console names one of its hostnames and the
// Exchange answers with that seat's Exchange hostname, key directory URL and
// status. Every case drives the signed route over real HTTP, through the
// production middleware chain (seat selection by Host, then the console
// signature check) and the production service and repository over a real
// database, and reads the answer back from the same route.

const (
	lookupConsoleA = "console-a.publisher.example"
	lookupConsoleB = "console-b.publisher.example"
)

// twoTenantLookupFixture serves two seats over one database, each with its own
// console hostname, and returns the fixture for the first seat.
func twoTenantLookupFixture(t *testing.T) (*consoleFixture, *consoleFixture) {
	t.Helper()
	first := startConsoleFixture(t)
	second := first.exchangeAs(t, exchangetest.Options{ExchangeDomain: secondSeatDomain})
	setConsoleHostname(t, first, first.seatID, lookupConsoleA)
	setConsoleHostname(t, first, second.seatID, lookupConsoleB)
	return first, second
}

// setConsoleHostname gives a seat its console hostname. It is a tier-2 arrange
// through the production seat-provision port, because no public surface sets a
// seat's console hostname yet: the seat setup command is that surface, and it
// does not exist yet.
func setConsoleHostname(t *testing.T, f *consoleFixture, tenantID, hostname string) {
	t.Helper()
	tenants := repo.NewSeatProvisionRepo()
	err := db.WithTx(f.ctx, f.pool, func(tx pgx.Tx) error {
		n, err := tenants.SetTenantConsoleHostname(f.ctx, tx, tenantID, hostname)
		if err == nil && n != 1 {
			t.Errorf("set console hostname on %s: %d rows, want 1", tenantID, n)
		}
		return err
	})
	if err != nil {
		t.Fatalf("set console hostname: %v", err)
	}
}

// lookupAt sends one seat lookup for hostname to baseURL with client, and
// returns the status and the decoded body.
func lookupAt(t *testing.T, f *consoleFixture, client *http.Client, baseURL, hostname string) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(consoleapi.TenantLookupRequest{ConsoleHostname: hostname})
	if err != nil {
		t.Fatalf("marshal lookup: %v", err)
	}
	req, err := http.NewRequestWithContext(f.ctx, http.MethodPost,
		baseURL+consoleapi.PathTenantLookup, strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("build lookup: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST lookup: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode lookup response: %v", err)
	}
	return resp.StatusCode, body
}

// assertTenantAnswer checks a lookup answered 200 with the seat on domain.
func assertTenantAnswer(t *testing.T, status int, body map[string]any, domain string) {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("lookup status = %d, body = %v, want 200", status, body)
	}
	want := map[string]any{
		"exchange_hostname": domain,
		"key_directory_url": "https://" + domain + "/.well-known/http-message-signatures-directory",
		"status":            string(repo.TenantStatusActive),
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("lookup %s = %v, want %v (body %v)", k, body[k], v, body)
		}
	}
}

func TestConsoleTenantLookup_EachConsoleHostnameReturnsItsOwnTenant(t *testing.T) {
	first, second := twoTenantLookupFixture(t)

	status, body := lookupAt(t, first, first.client, first.server.URL, lookupConsoleA)
	assertTenantAnswer(t, status, body, harnessExchangeDomain)

	status, body = lookupAt(t, first, first.client, first.server.URL, lookupConsoleB)
	assertTenantAnswer(t, status, body, secondSeatDomain)

	// The hostname is compared without case.
	status, body = lookupAt(t, second, second.client, second.server.URL, strings.ToUpper(lookupConsoleA))
	assertTenantAnswer(t, status, body, harnessExchangeDomain)
}

// The route is exempt from seat selection by Host: the answer depends on the
// hostname named in the body, never on the Host the request arrived on, and a
// Host that names no seat, an IP address, is not refused.
func TestConsoleTenantLookup_AnswersWhateverHostItArrivesOn(t *testing.T) {
	first, second := twoTenantLookupFixture(t)

	// Seat B's console hostname, asked on seat A's Exchange hostname.
	status, body := lookupAt(t, first, first.client, first.server.URL, lookupConsoleB)
	assertTenantAnswer(t, status, body, secondSeatDomain)
	// Seat A's console hostname, asked on seat B's Exchange hostname.
	status, body = lookupAt(t, second, second.client, second.server.URL, lookupConsoleA)
	assertTenantAnswer(t, status, body, harnessExchangeDomain)

	ipURL := "http://" + first.exchange.Server.Listener.Addr().String()
	status, body = lookupAt(t, first, first.client, ipURL, lookupConsoleA)
	assertTenantAnswer(t, status, body, harnessExchangeDomain)

	// Every other console route still selects its seat by Host, so the same
	// signed client is refused on the IP address there.
	status, body = postSigned(t, first, ipURL+consolePath(transport.ConsoleDenominationPath))
	assertRefused(t, "lookup", status, body, http.StatusServiceUnavailable, "unavailable")
}

// postSigned sends an empty signed console request to url.
func postSigned(t *testing.T, f *consoleFixture, url string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// An unknown console hostname, and an empty one, are refused as not_found
// (HTTP 404): no seat has it, and the refusal names no seat.
func TestConsoleTenantLookup_UnknownHostnameIsNotFound(t *testing.T) {
	first, _ := twoTenantLookupFixture(t)

	status, body := lookupAt(t, first, first.client, first.server.URL, "console-unknown.publisher.example")
	assertRefused(t, "lookup", status, body, http.StatusNotFound, "not_found")

	status, body = lookupAt(t, first, first.client, first.server.URL, "")
	assertRefused(t, "lookup", status, body, http.StatusNotFound, "not_found")

	// A seat's Exchange hostname is not its console hostname.
	status, body = lookupAt(t, first, first.client, first.server.URL, harnessExchangeDomain)
	assertRefused(t, "lookup", status, body, http.StatusNotFound, "not_found")
}

// The lookup requires the console's signature, like every console route, even
// though it needs no seat from Host: an unsigned request, and one signed by a
// key from a directory other than the configured console's, are refused as
// unauthenticated (HTTP 401) with no seat in the answer, on a seat hostname and
// on an IP address alike.
func TestConsoleTenantLookup_UnsignedOrWronglySignedIsRefused(t *testing.T) {
	first, _ := twoTenantLookupFixture(t)
	ipURL := "http://" + first.exchange.Server.Listener.Addr().String()
	unsigned := &http.Client{Transport: first.server.Client().Transport}
	imposter := first.imposterClient(t)

	for _, base := range []string{first.server.URL, ipURL} {
		status, body := lookupAt(t, first, unsigned, base, lookupConsoleA)
		assertRefused(t, "lookup", status, body, http.StatusUnauthorized, "unauthenticated")

		status, body = lookupAt(t, first, imposter, base, lookupConsoleA)
		assertRefused(t, "lookup", status, body, http.StatusUnauthorized, "unauthenticated")
	}
}
