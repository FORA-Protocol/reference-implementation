package wizard

import (
	"context"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// TestNamesExchange_ComparesTheAddressThePackageWasBuiltWith checks the
// connect step's comparison against the tenant's Exchange address. That
// address can carry a port the tenant's Exchange hostname does not, and the
// package announces the address it was built with.
func TestNamesExchange_ComparesTheAddressThePackageWasBuiltWith(t *testing.T) {
	ported := tenant.Tenant{
		ExchangeURL:    "http://exchange.publisher.example:8081",
		ExchangeDomain: "exchange.publisher.example",
	}
	plain := tenant.Tenant{ExchangeURL: "https://exchange.publisher.example", ExchangeDomain: "exchange.publisher.example"}
	for _, c := range []struct {
		name      string
		t         tenant.Tenant
		announced string
		want      bool
	}{
		{"the built address, with its port", ported, "http://exchange.publisher.example:8081", true},
		{"the hostname without the port", ported, "http://exchange.publisher.example", false},
		{"another port", ported, "http://exchange.publisher.example:9090", false},
		{"the built address, no port", plain, "https://EXCHANGE.publisher.example", true},
		{"another Exchange", plain, "https://exchange.other.example", false},
		{"no address known", tenant.Tenant{ExchangeDomain: "exchange.publisher.example"}, "https://exchange.publisher.example", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := tenant.NewContext(context.Background(), c.t)
			if got := namesExchange(c.announced, exchangeEndpointHost(ctx)); got != c.want {
				t.Fatalf("namesExchange(%q) = %v, want %v", c.announced, got, c.want)
			}
		})
	}
}
