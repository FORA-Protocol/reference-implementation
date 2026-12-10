//go:build integration

package app_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/app"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// The status route, read over HTTP on its own listener, the way an operator
// and the operator's tooling read it.

// statusEntry is one entry of the status route's answer.
type statusEntry struct {
	ConsoleHostname  string   `json:"console_hostname"`
	ConsoleOrigin    string   `json:"console_origin"`
	Source           string   `json:"source"`
	File             string   `json:"file"`
	Digest           string   `json:"digest"`
	ClientID         string   `json:"client_id"`
	ExchangeHostname string   `json:"exchange_hostname"`
	Status           string   `json:"status"`
	LookedUpAt       string   `json:"looked_up_at"`
	LastError        string   `json:"last_error"`
	Conflict         []string `json:"conflict"`
}

// statusSecret is the second tenant's client secret in these tests. No answer
// of the status route may carry it.
const statusSecret = "status-secret-1"

// TestStatus_ReportsEachHostnameAndItsFile adds the second tenant's file and
// refreshes. The route lists both hostnames: the current one from
// configuration, and the second one with its file's digest and client id and
// the lookup's answer. The answer carries no client secret.
func TestStatus_ReportsEachHostnameAndItsFile(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	status := startStatus(t, f)
	f.addSecondTenant(t)
	file := f.secondCredentials(secondClientID, statusSecret)
	f.writeCredentials(t, "second.json", file)
	f.refresh(t)

	raw, entries := readStatus(t, status)
	if strings.Contains(raw, statusSecret) || strings.Contains(raw, "client_secret") {
		t.Fatalf("the status route carries a client secret: %s", raw)
	}
	if len(entries) != 2 {
		t.Fatalf("the status route lists %d hostnames, want 2: %s", len(entries), raw)
	}
	current, second := entryFor(t, entries, f.currentHost()), entryFor(t, entries, secondConsoleHost)
	if current.Source != "configuration" || current.ClientID != testClientID || current.File != "" ||
		current.ExchangeHostname != testExchangeDomain || current.Status != exchangetest.SeatActive {
		t.Fatalf("the current hostname's entry is %+v", current)
	}
	sum := sha256.Sum256(mustJSON(t, file))
	want := statusEntry{
		ConsoleHostname: secondConsoleHost, ConsoleOrigin: f.originOn(secondConsoleHost), Source: "file",
		File: "second.json", Digest: "sha256:" + hex.EncodeToString(sum[:]), ClientID: secondClientID,
		ExchangeHostname: secondExchangeDomain, Status: exchangetest.SeatActive,
		LookedUpAt: second.LookedUpAt, Conflict: []string{},
	}
	if _, err := time.Parse(time.RFC3339, second.LookedUpAt); err != nil {
		t.Fatalf("looked_up_at %q is not RFC 3339: %v", second.LookedUpAt, err)
	}
	if !reflect.DeepEqual(second, want) {
		t.Fatalf("the second hostname's entry is %+v, want %+v", second, want)
	}
}

// TestStatus_ReportsAConflictWithBothFileNames names the second hostname from
// a second file. The route reports the conflict with both file names, and
// keeps reporting the client that was loaded before it.
func TestStatus_ReportsAConflictWithBothFileNames(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	status := startStatus(t, f)
	f.loadSecond(t)
	f.writeCredentials(t, "duplicate.json", f.secondCredentials("console-duplicate", "other"))
	f.refresh(t)

	_, entries := readStatus(t, status)
	second := entryFor(t, entries, secondConsoleHost)
	if !slices.Equal(second.Conflict, []string{"duplicate.json", "second.json"}) || second.ClientID != secondClientID {
		t.Fatalf("the conflicted hostname's entry is %+v", second)
	}
}

// TestStatus_ReportsAFailedLookupWithThePreviousTime holds the current
// hostname's lookup past the refresh deadline. The route reports the failure
// in last_error and keeps the time of the last lookup that succeeded. The
// second hostname's entry is not touched by it.
func TestStatus_ReportsAFailedLookupWithThePreviousTime(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	status := startStatus(t, f)
	f.loadSecond(t)
	_, entries := readStatus(t, status)
	before := entryFor(t, entries, f.currentHost())
	if before.LastError != "" || before.LookedUpAt == "" {
		t.Fatalf("before the failure the entry is %+v", before)
	}

	f.gate.hold(t, f.currentHost())
	f.refresh(t)
	_, entries = readStatus(t, status)
	after := entryFor(t, entries, f.currentHost())
	if !strings.Contains(after.LastError, "lookup") || after.LookedUpAt != before.LookedUpAt ||
		after.ExchangeHostname != testExchangeDomain {
		t.Fatalf("after a failed lookup the entry is %+v, was %+v", after, before)
	}
	if second := entryFor(t, entries, secondConsoleHost); second.LastError != "" {
		t.Fatalf("another hostname's failure reached the second entry: %+v", second)
	}
}

// TestStatus_IsNotServedOnThePublicListener asks the public listener for the
// status route under a served hostname. It answers 404, and only GET is
// served on the status listener.
func TestStatus_IsNotServedOnThePublicListener(t *testing.T) {
	f := startTenantsConsole(t, verifiedClaims())
	status := startStatus(t, f)
	f.loadSecond(t)
	for _, host := range []string{f.currentHost(), secondConsoleHost} {
		if code := f.statusOn(t, host, app.StatusPath); code != http.StatusNotFound {
			t.Fatalf("GET %s on the public listener under %s = %d, want 404", app.StatusPath, host, code)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, status.URL+app.StatusPath, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	resp, err := status.Client().Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", app.StatusPath, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST %s on the status listener = %d, want 405", app.StatusPath, resp.StatusCode)
	}
}

// TestStatus_EchoesTheRequestID reads the status route twice. A request that
// names a request id gets the same id back; a request without one gets a
// minted id, so the route's log lines and its answer carry the same id.
func TestStatus_EchoesTheRequestID(t *testing.T) {
	status := startStatus(t, startTenantsConsole(t, verifiedClaims()))
	for _, sent := range []string{"status-request-1", ""} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, status.URL+app.StatusPath, nil)
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if sent != "" {
			req.Header.Set("X-Request-ID", sent)
		}
		resp, err := status.Client().Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", app.StatusPath, err)
		}
		_ = resp.Body.Close()
		got := resp.Header.Get("X-Request-ID")
		if got == "" || (sent != "" && got != sent) {
			t.Fatalf("sent request id %q, the answer carries %q", sent, got)
		}
	}
}

// startStatus serves the status listener's handler over the fixture's tenant
// map on a listener of its own.
func startStatus(t *testing.T, f *consoleFixture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(app.StatusHandler(testutil.DiscardLogger(), f.tenants))
	t.Cleanup(srv.Close)
	return srv
}

// readStatus reads the status route and returns its raw answer and its
// entries.
func readStatus(t *testing.T, status *httptest.Server) (string, []statusEntry) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, status.URL+app.StatusPath, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	resp, err := status.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", app.StatusPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET %s = %d %s: %s", app.StatusPath, resp.StatusCode, resp.Header.Get("Content-Type"), raw)
	}
	var entries []statusEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		t.Fatalf("the status route's answer is not a list of entries: %v: %s", err, raw)
	}
	return raw, entries
}

// entryFor is the entry of host, failing the test when there is none.
func entryFor(t *testing.T, entries []statusEntry, host string) statusEntry {
	t.Helper()
	for _, e := range entries {
		if e.ConsoleHostname == host {
			return e
		}
	}
	t.Fatalf("the status route has no entry for %s: %+v", host, entries)
	return statusEntry{}
}
