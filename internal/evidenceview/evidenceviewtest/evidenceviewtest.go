// Package evidenceviewtest builds one complete, deterministic evidence
// response for tests: the Exchange's evidence row, the transaction state and
// the reporting obligation of a transaction whose two signatures are real.
//
// It is a package rather than a _test.go file because two packages need the
// same values: internal/evidencechain renders them into its recorded reports,
// and the fora-ledger command serves them from a stand-in admin plane. It
// imports evidenceview and nothing else from this repository, so either can
// import it without a cycle.
//
// The signatures are produced by two Ed25519 keypairs through the protocol
// SDK's own signing helpers, over the canonical bytes those helpers define. A fixture with hand-written signature
// strings would let every verification test pass against a verifier that
// returns true. The keypairs come from fixed seeds, so every run signs the same
// bytes with the same keys and recorded reports stay byte-for-byte comparable.
// The seeds are test-only and sign nothing else.
package evidenceviewtest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	forav1 "github.com/FORA-Protocol/protocol/gen/go/fora/v1"
	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidenceview"
)

// The fixture's identifiers. TransactionID is not a UUID; a test that needs
// one (the evidence page accepts nothing else) overrides it on its copy. It is
// not signed, so both signatures still verify.
const (
	OfferID       = "urn:fora:res:stoa-press:article-4711"
	TransactionID = "01JZ8QW2K3M4N5P6Q7R8S9T0V1"
	Tenant        = "stoa-press"
	RequesterID   = "https://agents.example"
	// AgentHost is the agent the Exchange attributed the transaction to.
	AgentHost   = "agents.example"
	Domain      = "agents.example"
	Idempotency = "idem-2f6c1a9e"
	// SignedURL is the bearer URL whose digest the Exchange stores. It is in
	// no evidence field, so a report that prints it has leaked it.
	SignedURL = "https://cdn.publisher.example/a/4711?exp=1786000000&kid=abc&sig=deadbeef"
)

// Fixture is the response's three parts, the two signing keys and the URL
// digest, as of Now.
type Fixture struct {
	Evidence    *evidenceview.Evidence
	Transaction *evidenceview.TransactionState
	Obligation  *evidenceview.ObligationState
	ExchangeKey ed25519.PrivateKey
	AgentKey    ed25519.PrivateKey
	URLDigest   string
	Now         time.Time
}

// Response is the fixture as the admin plane answers it.
func (f *Fixture) Response() evidenceview.Response {
	return evidenceview.Response{Evidence: f.Evidence, TransactionState: f.Transaction, ObligationState: f.Obligation}
}

// New builds an internally consistent transaction: the Exchange signed the
// offer, the agent signed an acceptance naming that offer, the Exchange stored
// the digest of the URL it minted and minted a pending reporting obligation.
// Every call returns new values, so a test may change its copy freely.
func New(tb testing.TB) *Fixture {
	tb.Helper()
	now := time.Date(2026, 8, 16, 12, 0, 0, 0, time.UTC)

	exchangePriv := SeededKey("fora-ledger fixture: exchange signing key")
	exchangePub, _ := exchangePriv.Public().(ed25519.PublicKey)
	agentPriv := SeededKey("fora-ledger fixture: agent signing key")
	agentPub, _ := agentPriv.Public().(ed25519.PublicKey)

	offer := &forav1.Offer{OfferId: OfferID, Exchange: "exchange.example"}
	offerCanonical, err := helpers.CanonicalOfferBytes(offer)
	if err != nil {
		tb.Fatalf("canonical offer bytes: %v", err)
	}
	offerSig, err := helpers.SignOffer(exchangePriv, offer)
	if err != nil {
		tb.Fatalf("sign offer: %v", err)
	}
	offer.Signature = offerSig

	requester := &forav1.Requester{Id: RequesterID, Domain: Domain}
	acceptanceCanonical, err := helpers.CanonicalAcceptanceBytes(offer, requester, Idempotency)
	if err != nil {
		tb.Fatalf("canonical acceptance bytes: %v", err)
	}
	acceptanceSig, err := helpers.SignOfferAcceptance(agentPriv, offer, requester, Idempotency)
	if err != nil {
		tb.Fatalf("sign acceptance: %v", err)
	}

	digest := sha256.Sum256([]byte(SignedURL))
	expiry := now.Add(15 * time.Minute)

	return &Fixture{
		ExchangeKey: exchangePriv,
		AgentKey:    agentPriv,
		URLDigest:   hex.EncodeToString(digest[:]),
		Now:         now,
		Evidence: &evidenceview.Evidence{
			TransactionID:                     TransactionID,
			TenantID:                          Tenant,
			OfferID:                           OfferID,
			OfferCanonicalBytes:               offerCanonical,
			OfferSig:                          offerSig,
			OfferSigAlgorithm:                 "EdDSA",
			ExchangeSigningPublicKey:          exchangePub,
			AgentAcceptanceSignature:          acceptanceSig,
			AgentAcceptanceCanonicalBytes:     acceptanceCanonical,
			AgentAcceptanceSignatureAlgorithm: "EdDSA",
			RequesterID:                       RequesterID,
			RequesterDomain:                   Domain,
			RequestIdempotencyKey:             Idempotency,
			AgentPublicKey:                    agentPub,
			CreatedAt:                         now,
		},
		Transaction: &evidenceview.TransactionState{
			// The derived per-item key: the signed request key with the offer
			// id appended, which is how the Exchange writes it.
			IdempotencyKey:  Idempotency + ":" + OfferID,
			AgentID:         AgentHost,
			SignedURLExpiry: &expiry,
			SignedURLHash:   digest[:],
		},
		Obligation: &evidenceview.ObligationState{
			State:     "PENDING",
			WindowEnd: now.Add(24 * time.Hour),
			CreatedAt: now,
		},
	}
}

// SeededKey derives a fixed Ed25519 key from a label: the label's SHA-256 is
// the 32-byte seed.
func SeededKey(label string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte(label))
	return ed25519.NewKeyFromSeed(seed[:])
}
