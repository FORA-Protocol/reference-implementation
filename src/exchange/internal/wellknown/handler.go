// Package wellknown serves the Exchange's public discovery surface after the
// WBA split: the FORA commercial overlay manifest at /.well-known/fora.json
// (WellKnownManifest, role=ROLE_EXCHANGE, no identity keys) AND the pure Web
// Bot Auth directory at /.well-known/http-message-signatures-directory: the
// selected seat's Ed25519 keys as a JWK Set.
//
// A seat's keys live ONLY in its WBA directory and are referenced elsewhere by
// RFC 7638 thumbprint (the RFC 9421 keyid), never republished in the overlay.
// The CloudFront RSA key remains an out-of-band edge-provisioning concern
// (CloudFront verifies natively against a trusted key group), so it is not
// served here.
package wellknown

import (
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown/server"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/regschema"
)

// keyClockSkew backdates the published not_before so a verifier whose clock
// runs slightly behind the Exchange never rejects a freshly built document.
// One hour matches the allowance every other issuer applies (the Broker's
// directory and the deployment key-generation tooling).
const keyClockSkew = time.Hour

// OfferKeyLifetime is the validity lifetime the production Exchange publishes
// for a seat's keys (the composition root passes it to NewDirectory).
// Long-lived deliberately: a key is retired by removing its file from the
// seat's key folder, not by its window running out.
const OfferKeyLifetime = 10 * 365 * 24 * time.Hour

// Config carries the inputs the Exchange's overlay manifest needs. The keys are
// published by the Directory, per seat.
type Config struct {
	Domain              string
	Endpoint            string // ExchangeService endpoint
	HealthEndpoint      string // health check endpoint (WellKnownManifest.health_endpoint)
	CatalogEndpoint     string // CatalogService endpoint
	BaseCurrency        string
	SupportedProfiles   []string
	MaxIntermediaryHops *int32

	// TermsURI is the terms of service document this Exchange serves and
	// TermsDigest pins which revision of it, so a registration can state which
	// document its operator accepted. The digest is published next to the URI
	// rather than inside the registration block on purpose: an Exchange that
	// inspects no registration data still needs to version its terms.
	TermsURI    string
	TermsDigest string

	// RegistrationDataSchema is the schema this Exchange publishes as the
	// registration_data shape it expects on Register. It is the loaded value the
	// Register gate will check payloads against, which is what keeps the
	// published schema and the enforced schema the same document. nil omits the
	// block, which is the wire's way of saying this Exchange inspects nothing.
	//
	// The type is the loaded *regschema.Schema rather than a bare Struct on
	// purpose. Only regschema.Load produces a usable one, so whatever reaches
	// this field has been held to the protocol's rules for a published schema —
	// a Struct here would have left that resting on the composition root
	// passing the checked variable rather than an unchecked one.
	RegistrationDataSchema *regschema.Schema
}

// New builds the Exchange's role=ROLE_EXCHANGE overlay-manifest handler. The
// manifest is schema-validated at construction, so a misconfiguration surfaces
// here rather than at the first request.
func New(cfg Config) (*server.Handler, error) {
	return server.NewHandler(manifestConfig(cfg))
}

// manifestConfig is the role=ROLE_EXCHANGE overlay manifest cfg describes.
func manifestConfig(cfg Config) server.Config {
	return server.Config{
		Role:                forawellknown.RoleExchange,
		Domain:              cfg.Domain,
		Endpoint:            cfg.Endpoint,
		HealthEndpoint:      cfg.HealthEndpoint,
		CatalogEndpoint:     cfg.CatalogEndpoint,
		BaseCurrency:        cfg.BaseCurrency,
		SupportedProfiles:   cfg.SupportedProfiles,
		MaxIntermediaryHops: cfg.MaxIntermediaryHops,
		TermsURI:            cfg.TermsURI,
		TermsDigest:         cfg.TermsDigest,
		// Document() is nil on a nil schema, which leaves the block absent.
		RegistrationDataSchema: cfg.RegistrationDataSchema.Document(),
	}
}
