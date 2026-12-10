package main

import (
	"net/http"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/termspreset"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/importer"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sitemapwalk"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sitemapwalk/sitemaptest"
)

// TestConfigFromEnv pins the variable names and the defaults an operator
// relies on: unset limits are the walker's defaults, set ones are read as
// given, the request timeout is the sitemap client's own, and an unset
// denomination reads as the server's: EUR, and an empty unit for termspreset's
// own default. The variables that named one Exchange seat are no longer read:
// setting them changes nothing.
func TestConfigFromEnv(t *testing.T) {
	for _, key := range []string{
		"EXCHANGE_DSN", "IMPORT_KEY_FILE",
		"IMPORT_REQUEST_TIMEOUT", "IMPORT_MAX_DOC_BYTES", "IMPORT_MAX_DOCUMENTS", "IMPORT_MAX_RESOURCES",
		"IMPORT_LISTING_TIMEOUT", "EXCHANGE_TERMS_CURRENCY", "EXCHANGE_TERMS_UNIT",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("EXCHANGE_DOMAIN", "exchange.example")
	t.Setenv("IMPORT_EXCHANGE_URL", "https://exchange.example")
	t.Setenv("IMPORT_EXCHANGE_RECIPIENT", "exchange.example:8081")
	got := withoutFetch(t, configFromEnv(), 10*time.Second)
	want := importer.Config{
		ListingTimeout: 5 * time.Minute,
		TermsDefaults:  termspreset.Defaults{Currency: "EUR"},
		Limits: sitemapwalk.Limits{
			MaxDocBytes:  sitemapwalk.DefaultMaxDocBytes,
			MaxDocuments: sitemapwalk.DefaultMaxDocuments,
			MaxResources: sitemapwalk.DefaultMaxResources,
		},
	}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if err := configFromEnv().Validate(); err == nil {
		t.Fatal("an empty config validated")
	}

	t.Setenv("EXCHANGE_DSN", "postgres://x")
	t.Setenv("IMPORT_KEY_FILE", "/keys/contributor-key.json")
	t.Setenv("IMPORT_REQUEST_TIMEOUT", "3s")
	t.Setenv("IMPORT_MAX_DOC_BYTES", "2048")
	t.Setenv("IMPORT_MAX_DOCUMENTS", "7")
	t.Setenv("IMPORT_MAX_RESOURCES", "99")
	t.Setenv("IMPORT_LISTING_TIMEOUT", "90s")
	t.Setenv("EXCHANGE_TERMS_CURRENCY", "USD")
	t.Setenv("EXCHANGE_TERMS_UNIT", "accesses")
	got = withoutFetch(t, configFromEnv(), 3*time.Second)
	want = importer.Config{
		DSN: "postgres://x", KeyPath: "/keys/contributor-key.json",
		ListingTimeout: 90 * time.Second,
		Limits:         sitemapwalk.Limits{MaxDocBytes: 2048, MaxDocuments: 7, MaxResources: 99},
		TermsDefaults:  termspreset.Defaults{Currency: "USD", Unit: "accesses"},
	}
	if got != want {
		t.Fatalf("configured = %+v, want %+v", got, want)
	}
	if err := configFromEnv().Validate(); err != nil {
		t.Fatalf("a complete config failed validation: %v", err)
	}
}

// withoutFetch returns cfg with its fetch client cleared, so the rest of it
// compares as a value, after failing unless the client is there with timeout
// as its own: the run builds no client of its own, so a config without one
// cannot run, and the client's timeout is what bounds one sitemap fetch.
func withoutFetch(t *testing.T, cfg importer.Config, timeout time.Duration) importer.Config {
	t.Helper()
	client, ok := cfg.Fetch.(*http.Client)
	if !ok {
		t.Fatalf("configFromEnv filled the sitemap client with %T, want the guarded *http.Client", cfg.Fetch)
	}
	if client.Timeout != timeout {
		t.Errorf("the sitemap client's timeout is %v, want %v", client.Timeout, timeout)
	}
	cfg.Fetch = nil
	return cfg
}

// TestConfigFromEnv_FetchesSitemapsThroughTheSSRFGuard: the client the command
// reads every sitemap through is the guarded one. A sitemap URL is whatever a
// publisher registered, so the client must refuse an internal address. The
// origin is on loopback and speaks https, so the scheme guard lets the request
// through and only the address guard can refuse it, before anything is
// dialled: the origin sees no request. A plain client would dial it and fail
// only at the TLS handshake, so the refusal text is what names the guard.
func TestConfigFromEnv_FetchesSitemapsThroughTheSSRFGuard(t *testing.T) {
	t.Setenv("IMPORT_REQUEST_TIMEOUT", "")
	origin := sitemaptest.NewTLSOrigin(t)
	sitemapURL := origin.Doc("/sitemap.xml", sitemaptest.Urlset())

	testutil.AssertGetRefusedByAddressGuard(t, configFromEnv().Fetch, sitemapURL, origin.Server)
	if hits := origin.Hits("/sitemap.xml"); hits != 0 {
		t.Fatalf("the sitemap client reached a loopback origin %d time(s)", hits)
	}
}
