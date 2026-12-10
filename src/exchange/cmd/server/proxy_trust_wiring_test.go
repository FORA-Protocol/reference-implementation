package main

import (
	"net/http"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/tenantmap"
)

// TestBuildWrapped_ProxyTrustRequiresExactOptIn proves the Exchange's boot
// wiring only trusts proxy headers on the exact opt-in values; the matrix and
// rationale live in testutil.AssertProxyTrustExactOptIn.
func TestBuildWrapped_ProxyTrustRequiresExactOptIn(t *testing.T) {
	testutil.AssertProxyTrustExactOptIn(t, func(inner http.Handler) http.Handler {
		// The probe path needs no seat, so an empty seat map serves it.
		tenants := tenantmap.New(nil, clock.System{}, discardLogger())
		return buildWrapped(discardLogger(), tenants, inner, consoleDeps{})
	})
}
