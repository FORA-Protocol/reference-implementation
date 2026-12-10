//go:build integration

package app_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/consoleapi"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/dialaddr"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/exchangeclient"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/exchangetest"
)

// TestExchangeClient_CallsTheTenantsExchangeAndLooksUpAtTheBase sends a call
// made for the second tenant and a tenant lookup through one client, on a
// network where both Exchange hostnames reach the test Exchange. The call
// names the second tenant's hostname as the Host, which the signature covers,
// so the Exchange verifies it and serves the second tenant. The tenant lookup
// goes to the configured address whatever tenant the context carries.
func TestExchangeClient_CallsTheTenantsExchangeAndLooksUpAtTheBase(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("ed25519 gen: %v", err)
	}
	directory := exchangetest.StartDirectory(t, priv)
	ex := exchangetest.Start(t, acquireTestDB(t), exchangetest.Options{
		DirectoryURL: directory, ExchangeDomain: testExchangeDomain, ContributorHost: testContributor,
	})
	ex.AddSeat(t, exchangetest.Seat{Domain: secondExchangeDomain, ConsoleHostname: secondConsoleHost})
	toExchange, err := dialaddr.Transport(ex.Server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("transport: %v", err)
	}
	client, err := exchangeclient.New(exchangeclient.Config{
		BaseURL: "http://" + testExchangeDomain, Directory: directory, SigningKey: priv, Base: toExchange,
	})
	if err != nil {
		t.Fatalf("exchange client: %v", err)
	}
	ctx := tenant.NewContext(t.Context(), tenant.Tenant{ExchangeURL: "http://" + secondExchangeDomain})

	if _, err := client.ListRegistrations(ctx, actorFor(verifiedClaims())); err != nil {
		t.Fatalf("a call for the second tenant: %v", err)
	}
	if _, err := client.LookupTenant(ctx, secondConsoleHost); err != nil {
		t.Fatalf("the tenant lookup: %v", err)
	}
	calls := ex.Calls()
	want := []exchangetest.Call{
		{Host: secondExchangeDomain, Path: consoleapi.PathListRegistrations},
		{Host: testExchangeDomain, Path: consoleapi.PathTenantLookup},
	}
	if len(calls) < 2 || calls[len(calls)-2] != want[0] || calls[len(calls)-1] != want[1] {
		t.Fatalf("the Exchange received %v, want the last two to be %v", calls, want)
	}
}
