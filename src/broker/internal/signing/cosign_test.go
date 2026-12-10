package signing_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/signing"
)

func TestCoSigner_NewCoSigner_RejectsBadKey(t *testing.T) {
	_, err := signing.NewCoSigner("d", ed25519.PrivateKey([]byte("short")), nil)
	if err == nil {
		t.Fatal("expected error for short private key")
	}
}

func TestCoSigner_NewCoSigner_RejectsEmptyDomain(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if _, err := signing.NewCoSigner("", priv, nil); err == nil {
		t.Fatal("expected error for empty domain")
	}
}

// The key a seed holds is the key the seed derives: the public half matches.
func TestKeyFromSeed(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	seed := priv.Seed()
	got, err := signing.KeyFromSeed(base64.RawURLEncoding.EncodeToString(seed))
	if err != nil {
		t.Fatalf("KeyFromSeed: %v", err)
	}
	want := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if !bytes.Equal(want, got.Public().(ed25519.PublicKey)) {
		t.Error("public key mismatch")
	}
}
