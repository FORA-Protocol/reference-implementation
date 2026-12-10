package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// TestResolveEd25519Key_RefusesAFileItCannotRead pins the fail-closed path for
// an explicitly configured key file that cannot be read: a mis-provisioned
// stack stops at boot rather than coming up without its key. The refusal names
// the setting once, in front of the read's error.
func TestResolveEd25519Key_RefusesAFileItCannotRead(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	missing := filepath.Join(t.TempDir(), "missing.pem")
	t.Setenv("FORA_ED25519_PRIVATE_PEM", "")
	t.Setenv("FORA_ED25519_PRIVATE_PEM_FILE", missing)
	_, _, err := resolveEd25519Key(logger)
	want := "FORA_ED25519_PRIVATE_PEM_FILE: open " + missing + ": no such file or directory"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

// TestResolveEd25519Key_FailsClosedWhenUnset pins that an unset Ed25519 key is a
// hard error: no ephemeral keypair is minted (which would invalidate every
// previously-signed URL on the next restart).
func TestResolveEd25519Key_FailsClosedWhenUnset(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("FORA_ED25519_PRIVATE_PEM", "")
	t.Setenv("FORA_ED25519_PRIVATE_PEM_FILE", "")
	if _, _, err := resolveEd25519Key(logger); err == nil {
		t.Fatal("want error when no Ed25519 key configured, got nil")
	}
}

// TestResolveRSAKeyIfConfigured_YieldsNothingWhenUnset is the RSA counterpart,
// and deliberately NOT the same contract. The Ed25519 key above is required by
// every tenant, so its absence fails closed at boot. The RSA key is needed only
// by tenants on the AWS_CLOUDFRONT_RSA scheme, so an unset one yields no key and
// no error here; the refusal is deferred to the first tenant that needs it (see
// installRSAKey and rsa_deferred_test.go). A configured-but-broken key still
// errors — covered by TestSetupDemoKeys_FailsOnMalformedRSAKey.
func TestResolveRSAKeyIfConfigured_YieldsNothingWhenUnset(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("FORA_RSA_PRIVATE_PEM", "")
	t.Setenv("FORA_RSA_PRIVATE_PEM_FILE", "")
	priv, err := resolveRSAKeyIfConfigured(logger)
	if err != nil {
		t.Fatalf("an absent RSA key must not be an error here: %v", err)
	}
	if priv != nil {
		t.Fatal("want no key when neither RSA setting is set")
	}
}

// TestResolveEd25519Key_LoadsFromFile exercises the file-injection path end to
// end: a PKCS#8 PEM (the shape `openssl genpkey -algorithm ED25519` and the e2e
// keygen one-shot write) is read from FORA_ED25519_PRIVATE_PEM_FILE and parsed
// back to the same keypair.
func TestResolveEd25519Key_LoadsFromFile(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	path := testfile.Write(t, "ed25519.pem", pemBytes)
	t.Setenv("FORA_ED25519_PRIVATE_PEM", "")
	t.Setenv("FORA_ED25519_PRIVATE_PEM_FILE", path)

	gotPub, gotPriv, err := resolveEd25519Key(logger)
	if err != nil {
		t.Fatalf("resolveEd25519Key: %v", err)
	}
	if !gotPriv.Equal(priv) {
		t.Fatal("resolved private key does not match the file's key")
	}
	if !gotPub.Equal(priv.Public()) {
		t.Fatal("resolved public key does not match the file's key")
	}
}
