//go:build integration

package main

import (
	"context"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// TestBootRefusesAnExchangeURLThatIsNotHTTPS drives the console's own main()
// against a real database. The console signs every call it makes to the
// Exchange, and its client to the Exchange has no address guard, so the boot
// stops on any CONSOLE_EXCHANGE_URL that is not an https origin and names the
// variable, never the value. Credentials in the URL would ride every call as an
// Authorization header, so they are refused too. An https origin gets past the
// check and stops at a later setting instead.
func TestBootRefusesAnExchangeURLThatIsNotHTTPS(t *testing.T) {
	dsn := db.StartPostgres(t, context.Background())
	boot := consoleBoot(t)
	for _, tc := range []struct {
		name, value string
		refused     bool
		// hidden is the refused value the log must not carry; "" when the
		// value is unset or is the refusal's own wording ("https://").
		hidden string
	}{
		{"plain http", "http://exchange.example", true, "http://exchange.example"},
		{"unset", "", true, ""},
		{"no host", "https://", true, ""},
		{"credentials", credentialsURL, true, credentialsURL},
		{"a path", "https://exchange.example/fora", true, "https://exchange.example/fora"},
		{"a trailing slash", "https://exchange.example/", true, "https://exchange.example/"},
		{"the default port spelled out", "https://exchange.example:443", true, "https://exchange.example:443"},
		{"an uppercase host", "https://Exchange.example", true, "https://Exchange.example"},
		{"https", "https://exchange.example", false, ""},
		{"https on another port", "https://exchange.example:8081", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"CONSOLE_DSN=" + dsn, "CONSOLE_EXCHANGE_URL=" + tc.value}
			if tc.refused {
				testutil.AssertRefused(t, boot,
					testutil.Refusal{Named: []string{"CONSOLE_EXCHANGE_URL"}, Value: tc.hidden}, env...)
				return
			}
			if stop := testutil.AssertBootStopped(t, boot, env...); strings.Contains(stop.Err, "CONSOLE_EXCHANGE_URL") {
				t.Fatalf("CONSOLE_EXCHANGE_URL=%q was refused with %q, want the boot to get past it", tc.value, stop.Err)
			}
		})
	}
}

// credentialsURL is an Exchange URL that carries runhttptest.RefusedPassword.
const credentialsURL = "https://console:" + runhttptest.RefusedPassword + "@exchange.example"
