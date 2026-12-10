package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/signing"
)

// signerFromEnv returns the Broker's signer over its identity key, published
// under domain.
func signerFromEnv(domain string) (*signing.CoSigner, error) {
	priv, err := identityKeyFromEnv()
	if err != nil {
		return nil, err
	}
	return signing.NewCoSigner(domain, priv, clock.System{})
}

// identityKeyFromEnv reads the Broker's identity key from the base64url seed
// in BROKER_ED25519_SEED or, when that is unset, from the PEM file
// BROKER_ED25519_KEY_FILE names. With neither set the Broker refuses to start;
// there is no way to opt out. Each refusal names its setting once, in front of
// the reason.
func identityKeyFromEnv() (ed25519.PrivateKey, error) {
	if seed := runhttp.EnvOr("BROKER_ED25519_SEED", ""); seed != "" {
		priv, err := signing.KeyFromSeed(seed)
		if err != nil {
			return nil, fmt.Errorf("BROKER_ED25519_SEED: %w", err)
		}
		return priv, nil
	}
	raw, err := runhttp.EnvFile("BROKER_ED25519_KEY_FILE")
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("no Broker identity key: set BROKER_ED25519_SEED or BROKER_ED25519_KEY_FILE")
	}
	priv, err := signing.KeyFromPEM(raw)
	if err != nil {
		return nil, fmt.Errorf("BROKER_ED25519_KEY_FILE: %w", err)
	}
	return priv, nil
}
