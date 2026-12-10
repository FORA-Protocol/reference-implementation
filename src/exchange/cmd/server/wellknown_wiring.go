package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/billing"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/wellknown"
)

// The wiring of the document this Exchange publishes at
// /.well-known/fora.json — what it advertises, and the cache the admission
// gates read OTHER parties' documents through.
//
// It sits beside main.go rather than in it because the composition root is at
// the repository's file-length cap. Nothing here is called from anywhere else.

// exchangeBaseCurrency is the currency this Exchange advertises in its well-known
// document: the FIRST of the configured ledger currencies. The protocol field
// holds a single value, so the order of EXCHANGE_BILLING_LEDGER is what decides
// it — adding a currency at the end of that list leaves the advertised value
// alone, and reordering the list changes it on purpose.
//
// It is read from the billing backend's own currencies rather than written as a
// literal, because base_currency is a claim about what every price this Exchange
// signs is denominated in, and only the billing adapter knows that. An unwired
// list yields the empty string, which publishes as no base currency — wrong, but
// visibly wrong, and it does not take the process down at boot.
func exchangeBaseCurrency(ledgerCurrencies []string) string {
	return billing.BaseCurrency(ledgerCurrencies)
}

// exchangeSupportedProfiles is the single source of truth for the extension
// profiles the Exchange advertises (WellKnownManifest.supported_profiles) AND
// projects on the discovery path (service.ExchangeConfig).
// The list itself is forawellknown.ExchangeProfiles, shared with the console
// and the onboarding preview. It is deployment-wide.
func exchangeSupportedProfiles() []string {
	return forawellknown.ExchangeProfiles()
}

func registerWellKnown(mux *http.ServeMux, d muxDeps) error {
	// The manifest built here is the one a seat with no terms of its own
	// publishes, on EXCHANGE_DOMAIN. It is built at boot only so that the
	// environment's terms pair is checked before anything is served; the served
	// manifest is the selected seat's.
	manifests := newTenantManifests(d.registration, d.ledgerCurrencies, d.seatAddress)
	_, err := wellknown.New(manifests.Config(repo.Tenant{Domain: d.seatAddress.domain}))
	if err != nil {
		// The terms pair is the half an operator sets by hand, and its rules live
		// in the protocol as protovalidate constraints on the manifest message.
		// They fire two layers down and report a constraint violation on a
		// manifest field, naming neither variable. Name them here so the boot
		// failure points at what to edit.
		return fmt.Errorf("register well-known (EXCHANGE_TERMS_URI=%q EXCHANGE_TERMS_DIGEST=%q): %w",
			d.registration.termsURI, d.registration.termsDigest, err)
	}
	manifests.RegisterRoutes(mux)
	// The key directory is the selected seat's: its key files, signed by each.
	wellknown.NewDirectory(d.tenantKeys, wellknown.OfferKeyLifetime, nil).RegisterRoutes(mux)
	return nil
}

// newTenantManifests builds the manifest each seat publishes: the seat's own
// domain, endpoints on that domain, and the terms TenantSettings resolves for
// it over the environment's pair. Everything else is the same for every seat.
// The seat map checks seats with one built from the same settings, so a seat it
// admits has a manifest to serve.
//
// Endpoint is the ExchangeService ORIGIN (e.g. https://exchange.example), NOT a
// service path: the manifest's top-level endpoint (WellKnownManifest.endpoint)
// is what a broker's well-known resolver reads to route a re-packaged execute,
// and Connect appends "/fora.v1.ExchangeService/<Method>" to that origin
// itself. A service-path value would double the path. The seat EXCHANGE_DOMAIN
// names is served from EXCHANGE_PUBLIC_ORIGIN (default https://<EXCHANGE_DOMAIN>);
// every other seat from https://<its domain>. CatalogEndpoint likewise rides
// the origin. HealthEndpoint is the liveness route on that same origin, served
// by the same listener as the RPCs, so a Broker probing it measures the address
// it would route to.
func newTenantManifests(
	registration registrationConfig, ledgerCurrencies []string, address seatAddress,
) *wellknown.TenantManifests {
	settings := service.TenantSettings{TermsURI: registration.termsURI, TermsDigest: registration.termsDigest}
	hops := exchangeMaxIntermediaryHops()
	current, currentOrigin := address.domain, address.origin
	base := wellknown.Config{
		BaseCurrency:           exchangeBaseCurrency(ledgerCurrencies),
		SupportedProfiles:      exchangeSupportedProfiles(),
		MaxIntermediaryHops:    &hops,
		RegistrationDataSchema: registration.schema,
	}
	return wellknown.NewTenantManifests(func(t repo.Tenant) wellknown.Config {
		origin := "https://" + t.Domain
		if strings.EqualFold(t.Domain, current) {
			origin = currentOrigin
		}
		cfg := base
		cfg.Domain = t.Domain
		cfg.Endpoint = origin
		cfg.HealthEndpoint = strings.TrimSuffix(origin, "/") + healthzPath
		cfg.CatalogEndpoint = origin
		cfg.TermsURI, cfg.TermsDigest = settings.Terms(t)
		return cfg
	})
}

// exchangeMaxIntermediaryHops reads EXCHANGE_MAX_INTERMEDIARY_HOPS (default 4):
// the maximum number of signatures the Exchange accepts on a request, every
// signature counted, the agent's included (FORA
// WellKnownManifest.max_intermediary_hops). The manifest publishes it and the
// signature gate enforces the same value, so a sender that stays within the
// published number is never refused by the gate.
func exchangeMaxIntermediaryHops() int32 {
	const def int32 = 4
	raw := runhttp.EnvOr("EXCHANGE_MAX_INTERMEDIARY_HOPS", "")
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 1<<20 {
		return def
	}
	return int32(n) //nolint:gosec // bounded to [1, 2^20] above
}

// newManifestCache builds the publisher-manifest cache over the shared
// SSRF-guarded fetch client. Every manifest is fetched over https on the port
// the host names. ExpectRole pins every fetched manifest to ROLE_PUBLISHER so a
// misrouted document (e.g. an agent or exchange manifest) is rejected at the
// cache.
func newManifestCache(client forawellknown.HTTPDoer) *forawellknown.Cache {
	return forawellknown.NewCache(forawellknown.CacheOptions{
		Client:     client,
		ExpectRole: forawellknown.RolePublisher,
	})
}
