// Package signing holds the Broker's ed25519 identity key: the key the Broker
// publishes in its own Web Bot Auth key directory.
//
// The Broker authenticates every request it sends an Exchange — each
// ResourceQuery of the discovery fan-out, and each TransactionRequest it
// re-packages from an agent's purchase — with its own RFC 9421 signature, which
// the relay HTTP client (xclient.NewSigningTransport) adds. That is the only
// signature such a request carries: FORA authenticates every caller through Web
// Bot Auth, so the Broker sends no signature header of its own design.
//
// Ed25519 is the only signing scheme — no HMAC, no shared secrets.
package signing

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/helpers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
)

// CoSigner holds the Broker's identity key and the domain it publishes it under.
type CoSigner struct {
	domain string
	priv   ed25519.PrivateKey
	clk    clock.Clock
}

// NewCoSigner constructs a CoSigner. priv must be 64 bytes (ed25519 private key).
// clk is the time source Now reports; pass clock.System{} in production, a
// deterministic clock in tests.
func NewCoSigner(domain string, priv ed25519.PrivateKey, clk clock.Clock) (*CoSigner, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("signing: private key must be %d bytes, got %d",
			ed25519.PrivateKeySize, len(priv))
	}
	if domain == "" {
		return nil, errors.New("signing: domain is required")
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &CoSigner{domain: domain, priv: priv, clk: clk}, nil
}

// Domain returns the broker's domain.
func (c *CoSigner) Domain() string { return c.domain }

// Now returns the signer's clock reading. The WBA publisher uses it to stamp the
// broker's own relay key with an issued-at → bounded not-after window anchored to
// the same clock the rest of the broker runs on (real time in production, a
// deterministic instant under test).
func (c *CoSigner) Now() time.Time { return c.clk.Now() }

// PublicKey returns the broker's ed25519 public key (for well-known publishing).
func (c *CoSigner) PublicKey() ed25519.PublicKey {
	return c.priv.Public().(ed25519.PublicKey)
}

// DirectorySigner returns the identity key as an SDK signer whose keyid is the
// key's RFC 7638 thumbprint. The Broker's key directory lists this key, so the
// directory response carries its signature.
func (c *CoSigner) DirectorySigner() (helpers.Signer, error) {
	keyID, err := helpers.Thumbprint(c.PublicKey())
	if err != nil {
		return nil, fmt.Errorf("signing: identity key thumbprint: %w", err)
	}
	return helpers.NewEd25519Signer(keyID, c.priv)
}

// KeyFromSeed returns the identity key a base64url seed (no padding) holds. A
// refusal is the reason alone and names no setting: the caller names the
// setting that holds seed, once, in front of it.
func KeyFromSeed(seed string) (ed25519.PrivateKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(seed)
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if len(raw) != ed25519.SeedSize {
		return nil, fmt.Errorf("must decode to %d bytes", ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(raw), nil
}

// KeyFromPEM returns the identity key in the first PEM block of data, whose
// payload is the 64-byte Ed25519 private key. A refusal is the reason alone
// and names no setting, as KeyFromSeed's is.
func KeyFromPEM(data []byte) (ed25519.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block")
	}
	if len(block.Bytes) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("PEM payload must be %d bytes for ed25519 private key",
			ed25519.PrivateKeySize)
	}
	return ed25519.PrivateKey(block.Bytes), nil
}
